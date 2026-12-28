package demo

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// Bounds for injected faults. A scenario can never exceed these, and every
// fault expires on its own, so a forgotten scenario cannot run forever.
const (
	MaxDelay     = 5 * time.Second
	MaxFaultTTL  = 15 * time.Minute
	DefaultTTL   = 5 * time.Minute
	maxBodyBytes = 4 << 10
)

var versionRe = regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}$`)

// FaultSpec is the body of POST /admin/fault.
type FaultSpec struct {
	// DelayMS adds latency to the service's main handler.
	DelayMS int `json:"delay_ms,omitempty"`
	// DBDelayMS adds latency inside the service's database operation.
	DBDelayMS int `json:"db_delay_ms,omitempty"`
	// ErrorRate is the fraction (0..1) of requests that fail with 503.
	ErrorRate float64 `json:"error_rate,omitempty"`
	// Version makes the service report itself as this version, as if a new
	// release had just been put out.
	Version string `json:"version,omitempty"`
	// TTLSeconds is how long the fault lasts. Default 300, max 900.
	TTLSeconds int `json:"ttl_seconds,omitempty"`
}

// FaultState is what GET /admin/fault returns.
type FaultState struct {
	FaultSpec
	Active    bool       `json:"active"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// Fault holds the currently injected fault. Safe for concurrent use.
type Fault struct {
	mu        sync.RWMutex
	spec      FaultSpec
	expiresAt time.Time
	now       func() time.Time
}

// NewFault returns an inactive fault injector.
func NewFault() *Fault { return &Fault{now: time.Now} }

// Validate checks a spec against the bounds above.
func (s FaultSpec) Validate() error {
	switch {
	case s.DelayMS < 0 || time.Duration(s.DelayMS)*time.Millisecond > MaxDelay:
		return errors.New("delay_ms must be between 0 and 5000")
	case s.DBDelayMS < 0 || time.Duration(s.DBDelayMS)*time.Millisecond > MaxDelay:
		return errors.New("db_delay_ms must be between 0 and 5000")
	case s.ErrorRate < 0 || s.ErrorRate > 1:
		return errors.New("error_rate must be between 0 and 1")
	case s.Version != "" && !versionRe.MatchString(s.Version):
		return errors.New("version must look like 1.2.3")
	case s.TTLSeconds < 0 || time.Duration(s.TTLSeconds)*time.Second > MaxFaultTTL:
		return errors.New("ttl_seconds must be between 0 and 900")
	}
	return nil
}

// Set activates spec until its TTL passes.
func (f *Fault) Set(spec FaultSpec) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	ttl := DefaultTTL
	if spec.TTLSeconds > 0 {
		ttl = time.Duration(spec.TTLSeconds) * time.Second
	}
	f.mu.Lock()
	f.spec, f.expiresAt = spec, f.now().Add(ttl)
	f.mu.Unlock()
	return nil
}

// Clear removes any active fault.
func (f *Fault) Clear() {
	f.mu.Lock()
	f.spec, f.expiresAt = FaultSpec{}, time.Time{}
	f.mu.Unlock()
}

// Current returns the active spec, or a zero spec once expired.
func (f *Fault) Current() FaultState {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.expiresAt.IsZero() || f.now().After(f.expiresAt) {
		return FaultState{}
	}
	exp := f.expiresAt
	return FaultState{FaultSpec: f.spec, Active: true, ExpiresAt: &exp}
}

// ShouldFail reports whether this request should fail, per ErrorRate.
func (f *Fault) ShouldFail() bool {
	r := f.Current().ErrorRate
	return r > 0 && rand.Float64() < r
}

// Sleep waits for d or until ctx ends, whichever is first. Respecting ctx
// is what lets a caller's deadline cut a slow operation short.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Handler serves GET, POST and DELETE on /admin/fault.
func (f *Fault) Handler(logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			WriteJSON(w, http.StatusOK, f.Current())
		case http.MethodPost:
			var spec FaultSpec
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&spec); err != nil {
				WriteError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if err := f.Set(spec); err != nil {
				WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			logger.Warn("fault injected", "delay_ms", spec.DelayMS, "db_delay_ms", spec.DBDelayMS, "error_rate", spec.ErrorRate, "version", spec.Version)
			WriteJSON(w, http.StatusOK, f.Current())
		case http.MethodDelete:
			f.Clear()
			logger.Info("fault cleared")
			WriteJSON(w, http.StatusOK, f.Current())
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})
}

// RequireToken rejects requests without "Authorization: Bearer <token>".
// An empty token disables the endpoint entirely rather than leaving it open.
func RequireToken(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			WriteError(w, http.StatusNotFound, "not found")
			return
		}
		got := r.Header.Get("Authorization")
		if subtle.ConstantTimeCompare([]byte(got), []byte("Bearer "+token)) != 1 {
			WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WriteJSON writes v as JSON with status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes {"error": msg}.
func WriteError(w http.ResponseWriter, status int, msg string) {
	WriteJSON(w, status, map[string]string{"error": msg})
}
