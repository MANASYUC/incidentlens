package investigate

import (
	"strings"
	"testing"
	"time"

	"github.com/MANASYUC/incidentlens/internal/incidents"
)

func sp(s string) *string   { return &s }
func fp(f float64) *float64 { return &f }

// bad builds n bad requests that all failed or were slow the same way.
func bad(n int, isError bool, durMs float64, callStatus string, callMs float64, callee string, seen bool) []badSpan {
	out := make([]badSpan, n)
	for i := range out {
		status := "ok"
		if isError {
			status = "error"
		}
		out[i] = badSpan{
			ex:      SpanExample{ID: "span:t" + itoa(int64(len(callee)*1000+i)) + ":s", TraceID: "t", Operation: "POST /x", DurationMs: durMs, Status: status},
			isError: isError, isSlow: durMs > 500,
		}
		if callee != "" {
			out[i].callID, out[i].callOp, out[i].callStatus, out[i].callMs, out[i].callee = sp("c"+itoa(int64(i))), sp("call "+callee), sp(callStatus), fp(callMs), sp(callee)
			out[i].calleeSeen = seen
		}
	}
	return out
}

func TestClassify(t *testing.T) {
	var in []badSpan
	in = append(in, bad(8, true, 5, "error", 3, "payment", true)...) // failed in the call to payment
	in = append(in, bad(2, true, 2, "", 0, "", false)...)            // failed on its own
	in = append(in, bad(5, false, 1500, "ok", 1400, "demo-db", false)...)
	in = append(in, bad(1, false, 900, "ok", 100, "demo-db", false)...) // slow, but not in the call

	got := classify(in)
	want := []struct {
		kind, where, dep string
		count            int
		share            float64
	}{
		{"errors", "dependency", "payment", 8, 0.8},
		{"errors", "self", "", 2, 0.2},
		{"latency", "dependency", "demo-db", 5, 5.0 / 6},
		{"latency", "self", "", 1, 1.0 / 6},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d causes, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Kind != w.kind || g.Where != w.where || g.Dependency != w.dep || g.Count != w.count || g.Share != w.share {
			t.Errorf("cause %d = %s/%s/%s n=%d share=%.3f, want %+v", i, g.Kind, g.Where, g.Dependency, g.Count, g.Share, w)
		}
		if len(g.Examples) > MaxExampleSpans {
			t.Errorf("cause %d keeps %d examples", i, len(g.Examples))
		}
	}
	if got[0].Examples[0].CallID == "" {
		t.Error("dependency cause should cite the failing call")
	}
	if got[2].Instrumented {
		t.Error("demo-db sends no telemetry, so it is not instrumented")
	}
}

// evidence is a payment outage: errors inside payment itself, with checkout
// calling it and holding its own incident.
func evidence() *Evidence {
	t0 := time.Date(2026, 12, 22, 17, 45, 0, 0, time.UTC)
	base := 0.0
	e := &Evidence{
		Incident: incidents.Incident{IncidentID: 1, Service: "payment", Status: "resolved", FirstWindow: t0, LastWindow: t0.Add(time.Minute)},
		Rules:    RuleSummary{MaxErrorRate: 0.05, MaxP95Ms: 500},
		Baseline: Baseline{Windows: 5, Requests: 600, ErrorRate: &base, P95Ms: fp(1.5), IDs: []string{"metric:payment@2026-12-22T17:44:30Z"}},
		Windows: []MetricWindow{
			{ID: "metric:payment@2026-12-22T17:45:00Z", ErrorRate: 0.4, Unhealthy: true, P95Ms: fp(1.4)},
			{ID: "metric:payment@2026-12-22T17:45:30Z", ErrorRate: 0.827, Unhealthy: true, P95Ms: fp(1.5)},
			{ID: "metric:payment@2026-12-22T17:46:00Z", ErrorRate: 0, P95Ms: fp(1.6)},
		},
		Problem:  []string{"errors"},
		BadSpans: 100,
		Causes: classify(append(bad(95, true, 0.4, "", 0, "", false),
			bad(5, true, 3, "error", 2, "demo-db", false)...)),
		Logs:    []LogGroup{{Level: "ERROR", Message: "payment provider unavailable", Count: 95, ExampleID: "log:abc"}},
		Callers: []Dependency{{Service: "checkout", Calls: 300, Errors: 95, Instrumented: true}},
		Related: []RelatedIncident{{ID: "incident:2", IncidentID: 2, Service: "checkout", Status: "resolved", SharedTraces: 95, Relation: "caller"}},
	}
	e.Gaps = gaps(e)
	return e
}

func TestDeterministicSelfCause(t *testing.T) {
	e := evidence()
	r := Deterministic(e)
	if r.Inconclusive || len(r.Hypotheses) == 0 {
		t.Fatalf("expected a hypothesis: %+v", r)
	}
	h := r.Hypotheses[0]
	if h.Confidence != High {
		t.Errorf("95%% of 100 failures inside payment should be high confidence, got %s (%s)", h.Confidence, h.Reasoning)
	}
	for _, want := range []string{"payment", "95.0%", "payment provider unavailable"} {
		if !strings.Contains(h.Description, want) {
			t.Errorf("hypothesis %q should mention %q", h.Description, want)
		}
	}
	if !strings.Contains(r.Summary, "errors most likely start inside payment itself") {
		t.Errorf("summary %q should place the cause in payment", r.Summary)
	}
	if !strings.Contains(r.ObservedImpact.Text, "82.7%") || !strings.Contains(r.ObservedImpact.Text, "checkout (incident #2)") {
		t.Errorf("impact %q should give the peak and the affected caller", r.ObservedImpact.Text)
	}
	if !strings.Contains(strings.Join(r.RecommendedChecks, "\n"), "Incident #2 on checkout") {
		t.Errorf("checks should say checkout's incident is a consequence: %q", r.RecommendedChecks)
	}
	if len(r.Hypotheses) != 1 {
		t.Errorf("a 5%% cause should be dropped, got %d hypotheses", len(r.Hypotheses))
	}
	if ps := Validate(r, e); len(ps) != 0 {
		t.Errorf("deterministic report fails validation: %v", ps)
	}
}

func TestDeterministicDependencyCause(t *testing.T) {
	e := evidence()
	e.Incident.Service = "checkout"
	e.Problem = []string{"latency"}
	e.Causes = classify(bad(30, false, 1600, "ok", 1500, "payment", true))
	e.Related = []RelatedIncident{{ID: "incident:1", IncidentID: 1, Service: "payment", Relation: "dependency"}}
	r := Deterministic(e)
	h := r.Hypotheses[0]
	if !strings.Contains(h.Description, "calls to payment") || !strings.Contains(h.Description, "incident #1") {
		t.Errorf("hypothesis should blame payment and cite its incident: %q", h.Description)
	}
	if !strings.Contains(r.Summary, "latency most likely comes from payment") {
		t.Errorf("summary %q", r.Summary)
	}
	if !strings.Contains(r.RecommendedChecks[0], "Open incident #1 on payment") {
		t.Errorf("first check should send the reader to payment's incident: %q", r.RecommendedChecks)
	}
	if ps := Validate(r, e); len(ps) != 0 {
		t.Errorf("validation: %v", ps)
	}
}

func TestDeterministicUninstrumentedDependencyCapsConfidence(t *testing.T) {
	e := evidence()
	e.Problem = []string{"latency"}
	e.Causes = classify(bad(40, false, 1500, "ok", 1450, "demo-db", false))
	e.Gaps = gaps(e)
	r := Deterministic(e)
	if c := r.Hypotheses[0].Confidence; c != Medium {
		t.Errorf("a cause inside an uninstrumented database can't be high confidence, got %s", c)
	}
	if !strings.Contains(strings.Join(r.Limitations, " "), "demo-db sends no telemetry") {
		t.Errorf("limitations should name the blind spot: %q", r.Limitations)
	}
	if !strings.Contains(r.RecommendedChecks[0], "query duration") {
		t.Errorf("check should point at the database: %q", r.RecommendedChecks[0])
	}
}

func TestDeterministicInconclusive(t *testing.T) {
	e := evidence()
	e.Causes, e.BadSpans, e.Logs = nil, 0, nil
	e.Gaps = gaps(e)
	r := Deterministic(e)
	if !r.Inconclusive || len(r.Hypotheses) != 0 {
		t.Fatalf("no failing requests should be inconclusive: %+v", r)
	}
	if !strings.Contains(strings.Join(r.Limitations, " "), "No failing or slow requests") {
		t.Errorf("limitations should say why: %q", r.Limitations)
	}
	if ps := Validate(r, e); len(ps) != 0 {
		t.Errorf("an inconclusive report is still valid: %v", ps)
	}
}

func TestValidate(t *testing.T) {
	e := evidence()
	r := Report{
		Summary:        "s",
		ObservedImpact: Statement{Text: "i", EvidenceIDs: []string{"metric:payment@2026-12-22T17:45:30Z"}},
		Hypotheses: []Hypothesis{
			{Description: "ok", Confidence: High, EvidenceIDs: []string{"log:abc", "incident:2"}},
			{Description: "made up", Confidence: "certain", EvidenceIDs: []string{"span:invented:1"}},
			{Description: "no citations", Confidence: Low},
		},
	}
	ps := Validate(r, e)
	var got []string
	for _, p := range ps {
		got = append(got, p.String())
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{`hypotheses[1]: confidence "certain"`, `hypotheses[1]: cites "span:invented:1"`, "hypotheses[2]: cites no evidence"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing problem %q in:\n%s", want, joined)
		}
	}
	if len(ps) != 3 {
		t.Errorf("want 3 problems, got %d:\n%s", len(ps), joined)
	}
	if ps := Validate(Report{}, e); len(ps) < 3 {
		t.Errorf("an empty report should fail on summary, impact and hypotheses: %v", ps)
	}
}

func TestCheckNumbers(t *testing.T) {
	e := evidence()
	r := Deterministic(e)
	if w := CheckNumbers(r, e); len(w) != 0 {
		t.Errorf("the deterministic report's own numbers should all check out: %v", w)
	}
	r = Report{
		Summary:        "Error rate peaked at 83% (82.7%) with p95 1.5 ms; 95% of failures were inside payment.",
		ObservedImpact: Statement{Text: "Error rate reached 64.2% and p95 hit 2.4 s."},
	}
	w := CheckNumbers(r, e)
	var got []string
	for _, p := range w {
		got = append(got, p.String())
	}
	want := []string{`observed_impact: "64.2%" matches no computed percentage`, `observed_impact: "2.4 s" matches no computed duration`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
