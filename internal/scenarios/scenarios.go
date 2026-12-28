// Package scenarios is the demo scenario controller. It can only run the
// allowlisted scenarios below, with bounded parameters and an automatic end,
// against the demo services it was configured with. Each run is recorded in
// scenario_runs as ground truth for evaluating detection and AI reports.
package scenarios

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Limits on a run.
const (
	DefaultDuration = 3 * time.Minute
	MaxDuration     = 10 * time.Minute
)

// Targets are the demo services' base URLs and the shared admin token.
type Targets struct {
	Checkout, Payment, Inventory, Traffic string
	AdminToken                            string
}

// step is one call a scenario makes on a demo service.
type step struct {
	target func(Targets) string
	path   string
	body   func(ttl int) any
}

// Scenario describes one allowlisted failure.
type Scenario struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Expected    string `json:"expected"`
	steps       []step
}

var catalog = map[string]Scenario{
	"bad_release": {
		Name: "bad_release", Title: "Bad release",
		Description: "Payment starts reporting version 1.1.0, which fails 40% of requests.",
		Expected:    "Payment and checkout error rates rise. The reports name the new version and the error behind it.",
		steps: []step{{func(t Targets) string { return t.Payment }, "/admin/fault",
			func(ttl int) any { return map[string]any{"version": "1.1.0", "error_rate": 0.4, "ttl_seconds": ttl} }}},
	},
	"payment_db_slowdown": {
		Name: "payment_db_slowdown", Title: "Payment database slowdown",
		Description: "Adds 1.1 s inside the payment service's database insert.",
		Expected:    "Payment and checkout p95 rise above 500 ms; latency incidents open on both.",
		steps: []step{{func(t Targets) string { return t.Payment }, "/admin/fault",
			func(ttl int) any { return map[string]any{"db_delay_ms": 1100, "ttl_seconds": ttl} }}},
	},
	"payment_outage": {
		Name: "payment_outage", Title: "Payment service outage",
		Description: "Payment returns 503 for 80% of requests.",
		Expected:    "Payment and checkout error rates rise; inventory stays healthy.",
		steps: []step{{func(t Targets) string { return t.Payment }, "/admin/fault",
			func(ttl int) any { return map[string]any{"error_rate": 0.8, "ttl_seconds": ttl} }}},
	},
	"inventory_slowdown": {
		Name: "inventory_slowdown", Title: "Inventory slowdown",
		Description: "Adds 600 ms to every inventory lookup (its deadline is 800 ms).",
		Expected:    "Inventory and checkout p95 rise; payment is unaffected.",
		steps: []step{{func(t Targets) string { return t.Inventory }, "/admin/fault",
			func(ttl int) any { return map[string]any{"delay_ms": 600, "ttl_seconds": ttl} }}},
	},
	"traffic_burst": {
		Name: "traffic_burst", Title: "Traffic burst",
		Description: "Raises synthetic traffic to 40 checkouts per second.",
		Expected:    "Throughput and queue activity rise. Latency may not, if the stack has headroom; that is a valid result.",
		steps: []step{{func(t Targets) string { return t.Traffic }, "/burst",
			func(ttl int) any { return map[string]any{"rps": 40, "ttl_seconds": ttl} }}},
	},
}

// Catalog lists the scenarios in a stable order.
func Catalog() []Scenario {
	out := make([]Scenario, 0, len(catalog))
	for _, s := range catalog {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ErrUnknown is returned for a scenario not in the allowlist.
var ErrUnknown = errors.New("unknown scenario")

// Controller runs scenarios.
type Controller struct {
	Pool    *pgxpool.Pool
	Targets Targets
	Client  *http.Client
}

// Run is a recorded scenario run.
type Run struct {
	RunID     int64           `json:"run_id"`
	Scenario  string          `json:"scenario"`
	Params    json.RawMessage `json:"params"`
	StartedAt time.Time       `json:"started_at"`
	EndsAt    time.Time       `json:"ends_at"`
	StoppedAt *time.Time      `json:"stopped_at"`
	Active    bool            `json:"active"`
}

// Start activates a scenario for d (clamped to MaxDuration). Only one
// scenario runs at a time: starting one resets the demo first.
func (c *Controller) Start(ctx context.Context, name string, d time.Duration) (*Run, error) {
	sc, ok := catalog[name]
	if !ok {
		return nil, ErrUnknown
	}
	if d <= 0 {
		d = DefaultDuration
	}
	if d > MaxDuration {
		return nil, fmt.Errorf("duration must be at most %s", MaxDuration)
	}
	if err := c.Reset(ctx); err != nil {
		return nil, err
	}
	ttl := int(d.Seconds())
	params := map[string]any{"duration_seconds": ttl, "steps": []any{}}
	var applied []any
	for _, st := range sc.steps {
		body := st.body(ttl)
		if err := c.call(ctx, http.MethodPost, st.target(c.Targets)+st.path, body); err != nil {
			_ = c.Reset(context.WithoutCancel(ctx))
			return nil, err
		}
		applied = append(applied, map[string]any{"path": st.path, "body": body})
	}
	params["steps"] = applied
	raw, _ := json.Marshal(params)
	r := &Run{Scenario: name, Params: raw}
	err := c.Pool.QueryRow(ctx, `
		INSERT INTO scenario_runs (scenario, params, ends_at) VALUES ($1, $2, now() + $3::float8 * interval '1 second')
		RETURNING run_id, started_at, ends_at`, name, raw, d.Seconds()).Scan(&r.RunID, &r.StartedAt, &r.EndsAt)
	r.Active = true
	return r, err
}

// Reset clears every fault and burst and marks running scenarios stopped.
func (c *Controller) Reset(ctx context.Context) error {
	var errs []error
	for _, u := range []string{c.Targets.Payment, c.Targets.Inventory, c.Targets.Checkout} {
		if u != "" {
			errs = append(errs, c.call(ctx, http.MethodDelete, u+"/admin/fault", nil))
		}
	}
	if c.Targets.Traffic != "" {
		errs = append(errs, c.call(ctx, http.MethodDelete, c.Targets.Traffic+"/burst", nil))
	}
	_, err := c.Pool.Exec(ctx, `UPDATE scenario_runs SET stopped_at = now() WHERE stopped_at IS NULL AND ends_at > now()`)
	errs = append(errs, err)
	return errors.Join(errs...)
}

// Status returns recent runs, newest first.
func (c *Controller) Status(ctx context.Context) ([]Run, error) {
	rows, err := c.Pool.Query(ctx, `
		SELECT run_id, scenario, params, started_at, ends_at, stopped_at,
		       stopped_at IS NULL AND ends_at > now()
		FROM scenario_runs ORDER BY started_at DESC LIMIT 20`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.RunID, &r.Scenario, &r.Params, &r.StartedAt, &r.EndsAt, &r.StoppedAt, &r.Active); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (c *Controller) call(ctx context.Context, method, url string, body any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Targets.AdminToken)
	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: %d %s", method, url, resp.StatusCode, bytes.TrimSpace(b))
	}
	return nil
}
