// Command payment simulates payment authorization with a database write.
// No real payment processor or card data is involved.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/demo"
)

type authorizeRequest struct {
	UserID      string `json:"user_id"`
	ProductID   string `json:"product_id"`
	AmountCents int    `json:"amount_cents"`
}

// ProviderError is a refusal from the (simulated) card processor.
type ProviderError struct{ Status int }

func (e *ProviderError) Error() string {
	return fmt.Sprintf("card processor answered %d", e.Status)
}

// CurrencyError is the bug in the demo's bad release: it began to require a
// currency that callers do not send.
type CurrencyError struct{ AmountCents int }

func (e *CurrencyError) Error() string {
	return fmt.Sprintf("no currency given for an amount of %d", e.AmountCents)
}

func convert(req authorizeRequest) error { return &CurrencyError{AmountCents: req.AmountCents} }

func main() {
	rt := demo.Setup("payment")
	pool, err := pgxpool.New(context.Background(), demo.Env("DEMO_DATABASE_URL", ""))
	if err != nil {
		rt.Logger.Error("connect demo db", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	rt.Route("POST /authorize", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req authorizeRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil ||
			req.UserID == "" || req.ProductID == "" || req.AmountCents <= 0 {
			demo.WriteError(w, http.StatusBadRequest, "invalid authorization request")
			return
		}

		fault := rt.Fault.Current()
		if fault.ErrorRate > 0 && rt.Fault.ShouldFail() {
			if fault.Version != "" {
				rt.Fail(ctx, "payment rejected", convert(req), "user_id", req.UserID)
				demo.WriteError(w, http.StatusInternalServerError, "payment failed")
				return
			}
			rt.Fail(ctx, "payment provider unavailable", &ProviderError{Status: http.StatusServiceUnavailable}, "user_id", req.UserID)
			demo.WriteError(w, http.StatusServiceUnavailable, "payment provider unavailable")
			return
		}
		if err := demo.Sleep(ctx, time.Duration(fault.DelayMS)*time.Millisecond); err != nil {
			return
		}

		id := uuid.New()
		err := rt.DB(ctx, "INSERT payments", func(ctx context.Context) error {
			// pg_sleep makes an injected slowdown happen inside the database,
			// so the DB span is genuinely long, not just the handler.
			_, err := pool.Exec(ctx,
				`INSERT INTO payments (id, user_id, product_id, amount_cents)
				 SELECT $1, $2, $3, $4 FROM pg_sleep($5::float8 / 1000)`,
				id, req.UserID, req.ProductID, req.AmountCents, fault.DBDelayMS)
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				rt.Logger.WarnContext(ctx, "payment write abandoned: caller deadline exceeded", "payment_id", id.String())
				return
			}
			rt.Fail(ctx, "payment write failed", err)
			demo.WriteError(w, http.StatusInternalServerError, "payment write failed")
			return
		}

		// Keep the synthetic table small: occasionally prune old rows.
		if rand.IntN(200) == 0 {
			go func() {
				_, _ = pool.Exec(context.WithoutCancel(ctx), `DELETE FROM payments WHERE created_at < now() - interval '30 minutes'`)
			}()
		}

		rt.Logger.InfoContext(ctx, "payment authorized", "payment_id", id.String(), "amount_cents", req.AmountCents)
		demo.WriteJSON(w, http.StatusOK, map[string]string{"payment_id": id.String(), "status": "authorized"})
	})

	if err := rt.Serve(demo.Env("HTTP_ADDR", ":8081")); err != nil {
		rt.Logger.Error("server exited", "err", err)
		os.Exit(1)
	}
}
