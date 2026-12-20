package healthclient

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/httpapi"
)

type downDB struct{}

func (downDB) Ping(context.Context) error { return errors.New("down") }

// startAPI runs the real handlers on a local test server.
func startAPI(t *testing.T, db httpapi.Pinger) *httptest.Server {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(httpapi.NewServer(db, logger, "test").Routes())
	t.Cleanup(srv.Close)
	return srv
}

func TestHealth(t *testing.T) {
	srv := startAPI(t, nil)
	got, err := New(srv.URL, time.Second).Health(context.Background())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if got.Status != "ok" {
		t.Errorf("status = %q, want ok", got.Status)
	}
}

func TestReadyReturnsStatusErrorWhenDatabaseDown(t *testing.T) {
	srv := startAPI(t, downDB{})
	_, err := New(srv.URL, time.Second).Ready(context.Background())

	var se *StatusError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want *StatusError", err)
	}
	if se.Code != http.StatusServiceUnavailable {
		t.Errorf("code = %d, want 503", se.Code)
	}
}

func TestTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	t.Cleanup(slow.Close)

	_, err := New(slow.URL, 50*time.Millisecond).Health(context.Background())
	if err == nil {
		t.Fatal("expected a timeout error, got nil")
	}
}
