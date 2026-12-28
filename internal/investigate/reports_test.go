package investigate

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
)

// Friday's report must still be there on Monday, when the telemetry it was
// computed from is gone.
func TestEndedIncidentKeepsItsReport(t *testing.T) {
	s := newScene(t, "health")
	ctx := context.Background()
	for i := range 25 {
		at := time.Duration(i) * time.Second
		s.span(i, "a", "", "checkout", "server", "error", "", at)
		s.span(i, "b", "a", "checkout", "client", "error", "payment", at)
	}
	r := &Reports{Pool: s.pool, Collector: NewCollector(s.pool, incidents.DefaultRules()), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	save := func(want int) {
		t.Helper()
		if n, err := r.SaveEnded(ctx); err != nil || n != want {
			t.Fatalf("saved %d, %v, want %d", n, err, want)
		}
	}
	save(0) // still open
	s.exec(`UPDATE incidents SET status = 'resolved', resolved_at = now() - interval '30 seconds'`)
	save(0) // late spans may still arrive
	s.exec(`UPDATE incidents SET resolved_at = now() - interval '5 minutes'`)
	_, live := s.report()
	save(1)
	save(0)
	s.exec(`DELETE FROM spans`)

	got, err := r.Saved(ctx, s.incident)
	if err != nil || got == nil {
		t.Fatalf("saved = %v, %v", got, err)
	}
	if got.Report.Summary != live.Summary || len(got.Report.Hypotheses) != 1 || got.Report.Hypotheses[0].EvidenceIDs[0] != "span:trace000:b" {
		t.Errorf("saved report = %+v, want %+v", got.Report, live)
	}
	if ps := Validate(got.Report, got.Evidence); len(ps) != 0 {
		t.Errorf("saved report fails validation: %v", ps)
	}
	// A report from before a list was added to the evidence reads as an empty
	// list, not as null.
	s.exec(`UPDATE incident_reports SET evidence = evidence - 'releases' - 'exceptions'`)
	if old, err := r.Saved(ctx, s.incident); err != nil || old.Evidence.Releases == nil || old.Evidence.Exceptions == nil {
		t.Errorf("older report = %+v, %v", old, err)
	}
	if none, err := r.Saved(ctx, 999); none != nil || err != nil {
		t.Errorf("unknown incident = %v, %v", none, err)
	}

	// An old incident whose telemetry expired before this feature existed
	// must not get an empty report on record.
	s.exec(`DELETE FROM incident_reports; UPDATE incidents SET resolved_at = now() - interval '2 days'`)
	save(0)
}
