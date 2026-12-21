package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// ShipperConfig configures a Shipper.
type ShipperConfig struct {
	// Endpoint is the full ingestion URL, e.g. http://api:8080/v1/telemetry/batches.
	Endpoint string
	// Token is sent as "Authorization: Bearer <token>".
	Token string
	// FlushInterval is the longest an item waits before being sent.
	FlushInterval time.Duration
	// MaxBatch is the most items sent in one request.
	MaxBatch int
	// MaxBuffer bounds memory. Items beyond it are dropped and counted.
	MaxBuffer int
}

// Stats are counters a service can expose so that lost telemetry is visible
// instead of silent. In-memory buffering means a crash loses whatever is
// buffered; these numbers make that limitation measurable.
type Stats struct {
	Sent    int64 `json:"sent"`
	Dropped int64 `json:"dropped"`
	Failed  int64 `json:"failed"`
}

// Shipper buffers spans and logs in memory and posts them in batches.
// It is safe for concurrent use.
type Shipper struct {
	cfg    ShipperConfig
	client *http.Client

	mu    sync.Mutex
	spans []Span
	logs  []Log

	sent, dropped, failed atomic.Int64

	kick chan struct{}
	done chan struct{}
	wg   sync.WaitGroup
}

// NewShipper starts a background flusher. Call Close to flush and stop.
func NewShipper(cfg ShipperConfig) *Shipper {
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 2 * time.Second
	}
	if cfg.MaxBatch <= 0 {
		cfg.MaxBatch = 500
	}
	if cfg.MaxBuffer <= 0 {
		cfg.MaxBuffer = 20000
	}
	s := &Shipper{
		cfg:    cfg,
		client: &http.Client{Timeout: 5 * time.Second},
		kick:   make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	s.wg.Add(1)
	go s.loop()
	return s
}

// AddSpans queues spans for shipping.
func (s *Shipper) AddSpans(spans ...Span) {
	s.mu.Lock()
	room := s.cfg.MaxBuffer - len(s.spans) - len(s.logs)
	if room < len(spans) {
		s.dropped.Add(int64(len(spans) - max(room, 0)))
		spans = spans[:max(room, 0)]
	}
	s.spans = append(s.spans, spans...)
	full := len(s.spans)+len(s.logs) >= s.cfg.MaxBatch
	s.mu.Unlock()
	if full {
		s.nudge()
	}
}

// AddLog queues one log event for shipping.
func (s *Shipper) AddLog(l Log) {
	s.mu.Lock()
	if len(s.spans)+len(s.logs) >= s.cfg.MaxBuffer {
		s.mu.Unlock()
		s.dropped.Add(1)
		return
	}
	s.logs = append(s.logs, l)
	full := len(s.spans)+len(s.logs) >= s.cfg.MaxBatch
	s.mu.Unlock()
	if full {
		s.nudge()
	}
}

// Stats returns a snapshot of the shipping counters.
func (s *Shipper) Stats() Stats {
	return Stats{Sent: s.sent.Load(), Dropped: s.dropped.Load(), Failed: s.failed.Load()}
}

// Close flushes what is buffered (bounded by ctx) and stops the flusher.
func (s *Shipper) Close(ctx context.Context) error {
	close(s.done)
	s.wg.Wait()
	return s.flushAll(ctx)
}

func (s *Shipper) nudge() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Shipper) loop() {
	defer s.wg.Done()
	t := time.NewTicker(s.cfg.FlushInterval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		case <-s.kick:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = s.flushAll(ctx)
		cancel()
	}
}

func (s *Shipper) flushAll(ctx context.Context) error {
	for {
		b := s.take()
		if b == nil {
			return nil
		}
		if err := s.post(ctx, b); err != nil {
			s.failed.Add(int64(len(b.Spans) + len(b.Logs)))
			return err
		}
		s.sent.Add(int64(len(b.Spans) + len(b.Logs)))
	}
}

// take removes up to MaxBatch items from the buffer.
func (s *Shipper) take() *Batch {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.spans)+len(s.logs) == 0 {
		return nil
	}
	b := &Batch{SchemaVersion: SchemaVersion, BatchID: uuid.NewString()}
	n := min(len(s.spans), s.cfg.MaxBatch)
	b.Spans, s.spans = append([]Span(nil), s.spans[:n]...), s.spans[n:]
	m := min(len(s.logs), s.cfg.MaxBatch-n)
	b.Logs, s.logs = append([]Log(nil), s.logs[:m]...), s.logs[m:]
	return b
}

// post sends one batch, retrying a few times on network errors and 429/5xx.
// The batch_id stays the same across retries, so the API can deduplicate.
func (s *Shipper) post(ctx context.Context, b *Batch) error {
	body, err := json.Marshal(b)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.Endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if s.cfg.Token != "" {
			req.Header.Set("Authorization", "Bearer "+s.cfg.Token)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK:
			return nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			lastErr = fmt.Errorf("ingest returned %d", resp.StatusCode)
		default:
			return fmt.Errorf("ingest rejected batch: %d", resp.StatusCode) // not retryable
		}
	}
	return lastErr
}
