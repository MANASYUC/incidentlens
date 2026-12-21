package telemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestShipperRetriesWithSameBatchID(t *testing.T) {
	var mu sync.Mutex
	var ids []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("missing token")
		}
		var b Batch
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		ids = append(ids, b.BatchID)
		first := len(ids) == 1
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusServiceUnavailable) // force one retry
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	s := NewShipper(ShipperConfig{Endpoint: srv.URL, Token: "secret", FlushInterval: time.Hour})
	s.AddLog(Log{EventID: "e1", Service: "checkout", Level: "info", Message: "hi", Timestamp: time.Now()})
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("batch ids = %v, want the same id twice", ids)
	}
	if got := s.Stats(); got.Sent != 1 || got.Failed != 0 {
		t.Errorf("stats = %+v", got)
	}
}

func TestShipperDropsBeyondBuffer(t *testing.T) {
	s := NewShipper(ShipperConfig{Endpoint: "http://127.0.0.1:1", FlushInterval: time.Hour, MaxBuffer: 2, MaxBatch: 100})
	for range 5 {
		s.AddLog(Log{EventID: "e"})
	}
	if got := s.Stats().Dropped; got != 3 {
		t.Errorf("dropped = %d, want 3", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_ = s.Close(ctx)
}
