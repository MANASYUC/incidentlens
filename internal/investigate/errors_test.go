package investigate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
)

func (s *scene) exception(trace int, spanID, svc, typ, msg string, at time.Duration) {
	s.t.Helper()
	id := fmt.Sprintf("trace%03d", trace)
	s.exec(`INSERT INTO exceptions (source_id, seq, recorded_at, service_id, trace_id, span_id, type, message, stacktrace)
		VALUES ($1, 0, $2, $3, $4, $5, $6, $7, 'at charge (pay.js:12)')`, "span:"+id+":"+spanID, s.t0.Add(at), s.ids[svc], id, spanID, typ, msg)
}

func (s *scene) version(svc, version string, since, lastSeen time.Duration) {
	s.t.Helper()
	s.exec(`INSERT INTO service_versions (service_id, version, since, last_seen) VALUES ($1, $2, $3, $4)`,
		s.ids[svc], version, s.t0.Add(since), s.t0.Add(lastSeen))
}

// The best clue is often one service down: what the code that failed said.
func TestReportNamesTheErrorOfTheBlamedService(t *testing.T) {
	s := newScene(t, "health")
	for i := range 25 {
		at := time.Duration(i) * time.Second
		s.span(i, "a", "", "checkout", "server", "error", "", at)
		s.span(i, "b", "a", "checkout", "client", "error", "payment", at)
		s.span(i, "c", "b", "payment", "server", "error", "", at)
		s.exception(i, "a", "checkout", "HTTPError", "503 from payment", at)
		// The same error about different orders is one error.
		s.exception(i, "c", "payment", "PoolTimeout", fmt.Sprintf("no connection for order %d", 1000+i), at)
	}
	// An error of a request that went well is not a clue.
	s.span(99, "a", "", "checkout", "server", "ok", "", time.Second)
	s.exception(99, "a", "checkout", "CacheMiss", "retried", time.Second)

	e, r := s.report()
	if len(e.Exceptions) != 2 {
		t.Fatalf("exceptions = %+v, want one per service", e.Exceptions)
	}
	var pay *ErrorGroup
	for i := range e.Exceptions {
		if e.Exceptions[i].Service == "payment" {
			pay = &e.Exceptions[i]
		}
	}
	if pay == nil || pay.Requests != 25 || pay.ExampleID != "span:trace000:c" || !strings.Contains(pay.Stacktrace, "pay.js") {
		t.Fatalf("payment's error = %+v", pay)
	}
	h := r.Hypotheses[0]
	if !strings.Contains(h.Description, `payment recorded "PoolTimeout: no connection for order 1000" in 25 of these requests`) || !slices.Contains(h.EvidenceIDs, pay.ExampleID) {
		t.Errorf("hypothesis = %+v", h)
	}
	if !slices.ContainsFunc(r.RecommendedChecks, func(c string) bool { return strings.Contains(c, "stack trace") && strings.Contains(c, "PoolTimeout") }) {
		t.Errorf("checks = %q", r.RecommendedChecks)
	}
}

func failingCheckout(t *testing.T) *scene {
	s := newScene(t, "health")
	for i := range 25 {
		s.span(i, "a", "", "checkout", "server", "error", "", time.Duration(i)*time.Second)
	}
	return s
}

// One request can be the example of the cause and of its error. Once is enough.
func TestHypothesisCitesEachRecordOnce(t *testing.T) {
	s := failingCheckout(t)
	for i := range 25 {
		s.exception(i, "a", "checkout", "PoolTimeout", "no connection", time.Duration(i)*time.Second)
	}
	_, r := s.report()
	ids := slices.Sorted(slices.Values(r.Hypotheses[0].EvidenceIDs))
	if len(ids) == 0 || len(slices.Compact(slices.Clone(ids))) != len(ids) {
		t.Errorf("evidence = %q", ids)
	}
}

func TestReportPointsAtAReleaseJustBefore(t *testing.T) {
	s := failingCheckout(t)
	s.version("checkout", "1.4.1", -3*time.Hour, -4*time.Minute)
	s.version("checkout", "1.4.2", -4*time.Minute, time.Minute)
	for i := range 40 {
		s.span(200+i, "a", "", "checkout", "server", "ok", "", -time.Duration(241+i)*time.Second)
	}
	s.exec(`UPDATE spans SET version = CASE WHEN start_time < $1 THEN '1.4.1' ELSE '1.4.2' END`, s.t0.Add(-4*time.Minute))

	e, r := s.report()
	if e.Version != "1.4.2" || len(e.Releases) != 1 {
		t.Fatalf("version = %q, releases = %+v", e.Version, e.Releases)
	}
	rel := e.Releases[0]
	if rel.ID != "release:checkout:1.4.2" || rel.Previous != "1.4.1" || rel.Requests != 25 || rel.Bad != 25 || rel.PreviousRequests != 40 || rel.PreviousBad != 0 {
		t.Errorf("release = %+v", rel)
	}
	h := r.Hypotheses[0]
	want := "checkout began to run version 1.4.2 in place of 1.4.1, 4 minutes before the first bad window. 100% of its requests on 1.4.2 failed or were slow, against 0% on 1.4.1."
	if !strings.Contains(h.Description, want) || !slices.Contains(h.EvidenceIDs, rel.ID) {
		t.Errorf("hypothesis = %+v", h)
	}
	// The summary is all an alert or the overview shows.
	if want := " It began to run version 1.4.2, 4 minutes before the first bad window."; !strings.HasSuffix(r.Summary, want) {
		t.Errorf("summary = %q, want it to end with %q", r.Summary, want)
	}
	if !strings.Contains(r.RecommendedChecks[0], "1.4.2") || !strings.Contains(r.RecommendedChecks[0], "does not prove") {
		t.Errorf("first check = %q", r.RecommendedChecks[0])
	}
}

func TestReleasesThatAreNotSuspects(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*scene)
	}{
		{"released yesterday", func(s *scene) {
			s.version("checkout", "1.0", -48*time.Hour, -24*time.Hour)
			s.version("checkout", "1.1", -24*time.Hour, time.Minute)
		}},
		{"released after the trouble began", func(s *scene) {
			s.version("checkout", "1.0", -48*time.Hour, 40*time.Second)
			s.version("checkout", "1.1", 45*time.Second, time.Minute)
		}},
		{"first version ever seen", func(s *scene) { s.version("checkout", "1.0", -4*time.Minute, time.Minute) }},
		{"a service that is not involved", func(s *scene) {
			s.version("checkout", "1.0", -48*time.Hour, time.Minute)
			s.version("payment", "1.0", -48*time.Hour, -5*time.Minute)
			s.version("payment", "1.1", -5*time.Minute, time.Minute)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := failingCheckout(t)
			c.setup(s)
			e, r := s.report()
			if len(e.Releases) != 0 || e.Version == "" {
				t.Errorf("version = %q, releases = %+v", e.Version, e.Releases)
			}
			if strings.Contains(strings.Join(r.RecommendedChecks, " "), "recent deploys") {
				t.Errorf("asks about deploys, though none was seen: %q", r.RecommendedChecks)
			}
		})
	}
}

// Not knowing the version is worth saying: a release cannot be ruled out.
func TestUnknownVersionIsAGap(t *testing.T) {
	e, _ := failingCheckout(t).report()
	if e.Version != "" || !slices.ContainsFunc(e.Gaps, func(g string) bool { return strings.Contains(g, "service.version") }) {
		t.Errorf("version = %q, gaps = %q", e.Version, e.Gaps)
	}
}

func TestSilenceAfterARelease(t *testing.T) {
	s := newScene(t, "silence")
	s.version("checkout", "1.0", -time.Hour, -time.Minute)
	s.version("checkout", "1.1", -time.Minute, 50*time.Second)
	e, r := s.report()
	if len(e.Releases) != 1 || !strings.Contains(r.RecommendedChecks[0], "1.1") {
		t.Errorf("releases = %+v, checks = %q", e.Releases, r.RecommendedChecks)
	}
}

// The version that ran during an old incident, not the one that runs now.
func TestVersionAtTheTimeOfTheIncident(t *testing.T) {
	s := failingCheckout(t)
	s.version("checkout", "1.0", -time.Hour, 10*time.Minute)
	s.version("checkout", "2.0", 10*time.Minute, time.Hour)
	e, err := NewCollector(s.pool, incidents.DefaultRules()).Collect(context.Background(), s.incident)
	if err != nil || e.Version != "1.0" {
		t.Errorf("version = %q, %v", e.Version, err)
	}
}
