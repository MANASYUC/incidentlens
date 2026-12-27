package investigate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/testdb"
)

type fakeInvestigator struct {
	report Report
	err    error
	calls  int
}

func (f *fakeInvestigator) Model() string { return "fake-model" }
func (f *fakeInvestigator) Investigate(ctx context.Context, e *Evidence) (Result, error) {
	f.calls++
	return Result{Report: f.report, InputTokens: 100, OutputTokens: 20, Model: "fake-model"}, f.err
}

func TestInvestigationJobs(t *testing.T) {
	pool := testdb.New(t)
	ctx := context.Background()
	var incID int64
	err := pool.QueryRow(ctx, `
		WITH s AS (INSERT INTO services (name) VALUES ('payment') RETURNING service_id)
		INSERT INTO incidents (fingerprint, service_id, status, title, opened_at, updated_at, first_window, last_window)
		SELECT 'x:payment:health', service_id, 'resolved', 'payment degraded', now(), now(), now(), now() FROM s
		RETURNING incident_id`).Scan(&incID)
	if err != nil {
		t.Fatal(err)
	}
	jobs := NewJobs(pool)
	fake := &fakeInvestigator{}
	r := &Runner{Jobs: jobs, Collector: NewCollector(pool, incidents.DefaultRules()), Investigator: fake,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	run := func() *Investigation {
		t.Helper()
		worked, err := r.RunOnce(ctx)
		if err != nil || !worked {
			t.Fatalf("RunOnce = %v, %v", worked, err)
		}
		list, _ := jobs.List(ctx, incID, 1)
		return &list[0]
	}
	request := func() (*Investigation, bool) {
		t.Helper()
		inv, created, err := jobs.Request(ctx, incID, "fake-model", 0)
		if err != nil {
			t.Fatal(err)
		}
		return inv, created
	}
	ownID := IncidentEvidenceID(incID)

	// A second request while one is queued returns the same one.
	a, created := request()
	b, again := request()
	if !created || again || a.ID != b.ID {
		t.Fatalf("dedupe: %d/%v then %d/%v", a.ID, created, b.ID, again)
	}

	// A valid report succeeds, with the evidence it saw stored.
	fake.report = Report{Summary: "s", ObservedImpact: Statement{Text: "i", EvidenceIDs: []string{ownID}}, Inconclusive: true}
	inv := run()
	if inv.State != "succeeded" || inv.Report == nil || *inv.InputTokens != 100 || inv.Model != "fake-model" {
		t.Fatalf("valid report: %+v", inv)
	}
	if full, err := jobs.Get(ctx, inv.ID); err != nil || full.Evidence == nil || full.Evidence.Incident.IncidentID != incID {
		t.Errorf("stored evidence = %+v, %v", full, err)
	}
	if worked, _ := r.RunOnce(ctx); worked {
		t.Error("nothing should be left to run")
	}

	// A report citing evidence that was never supplied fails, keeping the
	// report and the problems for inspection.
	request()
	fake.report = Report{Summary: "s", ObservedImpact: Statement{Text: "i"},
		Hypotheses: []Hypothesis{{Description: "made up", Confidence: High, EvidenceIDs: []string{"span:nope:1"}}}}
	inv = run()
	if inv.State != "failed" || len(inv.Problems) != 1 || inv.Report == nil {
		t.Errorf("invalid citations: state %s problems %v", inv.State, inv.Problems)
	}

	// A temporary error goes back to pending with backoff; a permanent one
	// fails at once.
	request()
	fake.err = TemporaryError{errors.New("overloaded")}
	inv = run()
	if inv.State != "pending" || inv.Attempts != 1 || inv.Error == nil {
		t.Errorf("temporary error: %+v", inv)
	}
	if _, err := pool.Exec(ctx, `UPDATE investigations SET available_at = now() WHERE investigation_id = $1`, inv.ID); err != nil {
		t.Fatal(err)
	}
	fake.err = errors.New("declined")
	inv = run()
	if inv.State != "failed" || inv.Attempts != 2 || *inv.Error != "declined" {
		t.Errorf("permanent error: %+v", inv)
	}
	if _, err := jobs.Get(ctx, 999999); !errors.Is(err, ErrNoInvestigation) {
		t.Errorf("unknown investigation err = %v", err)
	}
}
