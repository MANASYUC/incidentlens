package incidents

import (
	"strings"
	"testing"
)

func p(v float64) *float64 { return &v }
func n(v int) *int         { return &v }

func TestRulesForOneService(t *testing.T) {
	r := DefaultRules()
	r.MaxP95ByService = map[string]float64{"reports": 5000}
	w := Window{RequestCount: 100, P95Ms: p(2000)}
	if v, _ := r.For("reports").Classify(w); v != Healthy {
		t.Errorf("reports is slow by design, got %v", v)
	}
	if v, _ := r.For("checkout").Classify(w); v != Unhealthy {
		t.Errorf("checkout keeps the default limit, got %v", v)
	}
}

func TestLimitsCoverEveryEnvironment(t *testing.T) {
	r := DefaultRules().With(0.05, 500, map[string]float64{"reports": 5000, "uploads@staging": 9000})
	for svc, want := range map[string]float64{"reports": 5000, "reports@staging": 5000, "uploads@staging": 9000, "uploads": 500} {
		if got := r.For(svc).MaxP95Ms; got != want {
			t.Errorf("limit for %s = %g, want %g", svc, got, want)
		}
	}
}

func TestClassify(t *testing.T) {
	r := DefaultRules()
	cases := []struct {
		name string
		w    Window
		want Verdict
	}{
		{"too few requests", Window{RequestCount: 5, ErrorCount: 5}, Insufficient},
		{"normal", Window{RequestCount: 100, ErrorCount: 1, P95Ms: p(40)}, Healthy},
		{"exactly at error threshold", Window{RequestCount: 100, ErrorCount: 5, P95Ms: p(40)}, Healthy},
		{"errors", Window{RequestCount: 100, ErrorCount: 6, P95Ms: p(40)}, Unhealthy},
		{"slow", Window{RequestCount: 100, P95Ms: p(900)}, Unhealthy},
		{"no latency data", Window{RequestCount: 100}, Healthy},
		{"one unlucky request in ten", Window{RequestCount: 10, ErrorCount: 1, P95Ms: p(40)}, Healthy},
		{"three failures in ten", Window{RequestCount: 10, ErrorCount: 3, P95Ms: p(40)}, Unhealthy},
		{"one slow request in ten", Window{RequestCount: 10, P95Ms: p(900), SlowCount: n(1)}, Healthy},
		{"three slow requests in ten", Window{RequestCount: 10, P95Ms: p(900), SlowCount: n(3)}, Unhealthy},
	}
	for _, c := range cases {
		if got, why := r.Classify(c.w); got != c.want {
			t.Errorf("%s: got %v (%s), want %v", c.name, got, why, c.want)
		}
	}
	if _, why := r.Classify(Window{RequestCount: 100, ErrorCount: 50, P95Ms: p(900)}); !strings.Contains(why, "and") {
		t.Errorf("both reasons expected, got %q", why)
	}
}

// run feeds a sequence of verdicts (U, H, I) and returns the action kinds.
func run(r Rules, seq string) (State, []string) {
	var s State
	var kinds []string
	for _, c := range seq {
		v := map[rune]Verdict{'U': Unhealthy, 'H': Healthy, 'I': Insufficient}[c]
		var acts []Action
		s, acts = r.Step(s, v, "x")
		for _, a := range acts {
			kinds = append(kinds, a.Kind)
		}
	}
	return s, kinds
}

func TestLifecycle(t *testing.T) {
	r := DefaultRules()
	cases := []struct {
		seq   string
		kinds string
		final string
	}{
		{"U", "", ""},            // one bad window is not an incident
		{"UH", "", ""},           // a blip clears
		{"UU", "opened", "open"}, // two in a row opens
		{"UUUU", "opened unhealthy unhealthy", "open"}, // persisting updates the same incident
		{"UUH", "opened recovering", "recovering"},     //
		{"UUHU", "opened recovering reopened", "open"}, // flapping reopens, no new incident
		{"UUHHH", "opened recovering resolved", ""},    // three healthy resolves
		{"UUHIHIH", "opened recovering resolved", ""},  // insufficient windows neither help nor hurt
		{"UUIIIIII", "opened", "open"},                 // silence never resolves an incident
		{"UIU", "opened", "open"},                      // insufficient doesn't break a streak
	}
	for _, c := range cases {
		s, kinds := run(r, c.seq)
		if strings.Join(kinds, " ") != c.kinds || s.Incident != c.final {
			t.Errorf("%s: kinds=%q final=%q, want %q %q", c.seq, strings.Join(kinds, " "), s.Incident, c.kinds, c.final)
		}
	}
}
