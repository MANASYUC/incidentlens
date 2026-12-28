// Command traffic-generator sends repeatable synthetic checkouts at a capped
// rate. Its control API (token-guarded) lets the scenario controller run a
// bounded traffic burst that ends on its own.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/MANASYUC/incidentlens/internal/demo"
)

const (
	maxRPS      = 50
	maxBurstTTL = 10 * time.Minute
	maxInFlight = 200
)

var products = []string{"p-keyboard", "p-mouse", "p-monitor", "p-headphones", "p-webcam", "p-out-of-stock"}

type generator struct {
	baseRPS  float64
	mu       sync.Mutex
	burstRPS float64
	burstEnd time.Time

	sent, inFlight atomic.Int64
	byStatus       sync.Map // string -> *atomic.Int64
}

func (g *generator) rps() float64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.burstEnd.IsZero() && time.Now().Before(g.burstEnd) {
		return g.burstRPS
	}
	return g.baseRPS
}

func (g *generator) count(key string) {
	v, _ := g.byStatus.LoadOrStore(key, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	base, _ := strconv.ParseFloat(demo.Env("BASE_RPS", "5"), 64)
	g := &generator{baseRPS: min(max(base, 0), maxRPS)}
	target := demo.Env("CHECKOUT_URL", "http://localhost:8083") + "/checkout"
	// A fixed seed makes the sequence of users and products repeatable.
	rng := rand.New(rand.NewPCG(42, uint64(len(target))))
	client := &http.Client{Timeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		next := time.Now()
		for ctx.Err() == nil {
			rps := g.rps()
			if rps <= 0 {
				time.Sleep(500 * time.Millisecond)
				next = time.Now()
				continue
			}
			next = next.Add(time.Duration(float64(time.Second) / rps))
			if d := time.Until(next); d > 0 {
				time.Sleep(d)
			} else if d < -time.Second {
				next = time.Now() // fell far behind; don't try to catch up in a flood
			}
			if g.inFlight.Load() >= maxInFlight {
				g.count("skipped_backpressure")
				continue
			}
			body, _ := json.Marshal(map[string]string{
				"user_id":    fmt.Sprintf("u-%04d", rng.IntN(500)),
				"product_id": products[rng.IntN(len(products))],
			})
			g.inFlight.Add(1)
			g.sent.Add(1)
			go func() {
				defer g.inFlight.Add(-1)
				req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, target, bytes.NewReader(body))
				if err != nil {
					g.count("bad_target")
					return
				}
				req.Header.Set("Content-Type", "application/json")
				resp, err := client.Do(req)
				if err != nil {
					g.count("network_error")
					return
				}
				resp.Body.Close()
				g.count(strconv.Itoa(resp.StatusCode))
			}()
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		demo.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		statuses := map[string]int64{}
		g.byStatus.Range(func(k, v any) bool { statuses[k.(string)] = v.(*atomic.Int64).Load(); return true })
		g.mu.Lock()
		burstActive := time.Now().Before(g.burstEnd)
		g.mu.Unlock()
		demo.WriteJSON(w, http.StatusOK, map[string]any{
			"current_rps": g.rps(), "base_rps": g.baseRPS, "burst_active": burstActive,
			"sent": g.sent.Load(), "in_flight": g.inFlight.Load(), "responses": statuses,
		})
	})
	mux.Handle("/burst", demo.RequireToken(demo.Env("ADMIN_TOKEN", ""), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			var req struct {
				RPS        float64 `json:"rps"`
				TTLSeconds int     `json:"ttl_seconds"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil ||
				req.RPS <= 0 || req.RPS > maxRPS || req.TTLSeconds <= 0 ||
				time.Duration(req.TTLSeconds)*time.Second > maxBurstTTL {
				demo.WriteError(w, http.StatusBadRequest, fmt.Sprintf("rps must be in (0,%d], ttl_seconds in (0,600]", maxRPS))
				return
			}
			g.mu.Lock()
			g.burstRPS, g.burstEnd = req.RPS, time.Now().Add(time.Duration(req.TTLSeconds)*time.Second)
			g.mu.Unlock()
			logger.Warn("burst started", "rps", req.RPS, "ttl_seconds", req.TTLSeconds)
		case http.MethodDelete:
			g.mu.Lock()
			g.burstEnd = time.Time{}
			g.mu.Unlock()
			logger.Info("burst cleared")
		default:
			demo.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		demo.WriteJSON(w, http.StatusOK, map[string]any{"current_rps": g.rps()})
	})))

	srv := &http.Server{Addr: demo.Env("HTTP_ADDR", ":8084"), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	logger.Info("traffic generator started", "target", target, "base_rps", g.baseRPS)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		logger.Error("server exited", "err", err)
		os.Exit(1)
	}
}
