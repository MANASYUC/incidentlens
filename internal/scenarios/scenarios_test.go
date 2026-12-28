package scenarios

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/testdb"
)

// fakeDemo records calls the way the real demo services would receive them.
type fakeDemo struct {
	mu    sync.Mutex
	calls []string
	fail  bool
}

func (f *fakeDemo) server(t *testing.T, name string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", 401)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		call := name + " " + r.Method + " " + r.URL.Path
		if v, ok := body["ttl_seconds"]; ok {
			call += " ttl=" + jsonString(v)
		}
		f.calls = append(f.calls, call)
		if f.fail && r.Method == http.MethodPost {
			http.Error(w, "boom", 500)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func jsonString(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestCatalogIsAllowlist(t *testing.T) {
	got := []string{}
	for _, s := range Catalog() {
		got = append(got, s.Name)
	}
	want := `["bad_release","inventory_slowdown","payment_db_slowdown","payment_outage","traffic_burst"]`
	if jsonString(got) != want {
		t.Fatalf("catalog = %v, want %s", got, want)
	}
	c := &Controller{}
	if _, err := c.Start(context.Background(), "drop_database", 0); !errors.Is(err, ErrUnknown) {
		t.Fatalf("unknown scenario err = %v", err)
	}
	if _, err := c.Start(context.Background(), "payment_outage", time.Hour); err == nil {
		t.Fatal("over-long duration accepted")
	}
}

func TestStartResetsAppliesAndRecords(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	f := &fakeDemo{}
	c := &Controller{Pool: pool, Targets: Targets{
		Checkout: f.server(t, "checkout").URL, Payment: f.server(t, "payment").URL,
		Inventory: f.server(t, "inventory").URL, Traffic: f.server(t, "traffic").URL, AdminToken: "tok",
	}}
	run, err := c.Start(ctx, "payment_db_slowdown", 90*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !run.Active || run.EndsAt.Sub(run.StartedAt).Round(time.Second) != 90*time.Second {
		t.Errorf("run = %+v", run)
	}
	last := f.calls[len(f.calls)-1]
	if last != "payment POST /admin/fault ttl=90" {
		t.Errorf("last call = %q", last)
	}
	if len(f.calls) != 5 { // 4 resets, then the fault
		t.Errorf("calls = %v", f.calls)
	}

	if err := c.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err := c.Status(ctx)
	if err != nil || len(runs) != 1 || runs[0].Active || runs[0].StoppedAt == nil {
		t.Fatalf("after reset runs = %+v (%v), want one stopped run", runs, err)
	}

	// A demo service refusing the fault: no run is recorded and faults are cleared.
	f.fail = true
	if _, err := c.Start(ctx, "payment_outage", 0); err == nil {
		t.Fatal("start succeeded although the demo service failed")
	}
	runs, _ = c.Status(ctx)
	if len(runs) != 1 {
		t.Errorf("runs = %d, want 1 (failed start not recorded)", len(runs))
	}
}
