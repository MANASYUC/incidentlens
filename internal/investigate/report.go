package investigate

import (
	"fmt"
	"strings"

	"github.com/MANASYUC/incidentlens/internal/incidents"
)

// Confidence labels a report may use.
const (
	Low    = "low"
	Medium = "medium"
	High   = "high"
)

// Report is the structured result of an investigation. The deterministic
// baseline and the AI investigation both produce it, so they can be shown
// and compared the same way.
type Report struct {
	Summary           string       `json:"summary"`
	ObservedImpact    Statement    `json:"observed_impact"`
	Hypotheses        []Hypothesis `json:"hypotheses"`
	RecommendedChecks []string     `json:"recommended_checks"`
	Limitations       []string     `json:"limitations"`
	// Inconclusive is true when the evidence does not locate a cause.
	Inconclusive bool `json:"inconclusive"`
}

// Statement is a claim with the evidence behind it.
type Statement struct {
	Text        string   `json:"text"`
	EvidenceIDs []string `json:"evidence_ids"`
}

// Hypothesis is one possible explanation.
type Hypothesis struct {
	Description string   `json:"description"`
	Confidence  string   `json:"confidence"`
	EvidenceIDs []string `json:"evidence_ids"`
	// Reasoning says why this confidence, in one sentence.
	Reasoning string `json:"reasoning"`
}

// Deterministic writes a report from computed findings only: no model, the
// same output for the same evidence. It is the baseline any AI report has
// to beat.
func Deterministic(e *Evidence) Report {
	if e.Silence != nil {
		return silenceReport(e)
	}
	svc := e.Incident.Service
	r := Report{Hypotheses: []Hypothesis{}, RecommendedChecks: []string{}, Limitations: append([]string{}, e.Gaps...)}
	r.ObservedImpact = impact(e)

	related := map[string]RelatedIncident{}
	for _, ri := range e.Related {
		related[ri.Service] = ri
	}
	r.RecommendedChecks = append(r.RecommendedChecks, releaseChecks(e)...)
	for _, cs := range e.Causes {
		if cs.Share < 0.1 || len(r.Hypotheses) == 4 {
			continue
		}
		h := Hypothesis{Confidence: confidence(e, cs), EvidenceIDs: causeIDs(cs)}
		pct := incidents.Percent(cs.Share)
		what := map[string]string{"errors": "failed", "latency": "were slow"}[cs.Kind]
		total := countKind(e, cs.Kind)
		switch cs.Where {
		case "dependency":
			h.Description = fmt.Sprintf("%s's %s from its calls to %s (%s): %d of %d requests that %s (%s) %s in that call, which took a median %s.",
				svc, kindNoun(cs.Kind)+" "+comes(cs.Kind), cs.Dependency, cs.Operation, cs.Count, total, what, pct, failVerb(cs.Kind), ms(cs.MedianCallMs))
			if ri, ok := related[cs.Dependency]; ok {
				h.Description += fmt.Sprintf(" %s has its own incident #%d over the same period.", cs.Dependency, ri.IncidentID)
				h.EvidenceIDs = append(h.EvidenceIDs, ri.ID)
			}
			explain(e, &h, cs.Dependency)
			if lg := topLog(e); lg != nil && len(r.Hypotheses) == 0 && topError(e, cs.Dependency) == nil {
				h.Description += fmt.Sprintf(" %s's most frequent %s log was %q (%d times).", svc, strings.ToLower(lg.Level), lg.Message, lg.Count)
				h.EvidenceIDs = append(h.EvidenceIDs, lg.ExampleID)
			}
			r.RecommendedChecks = append(r.RecommendedChecks, dependencyCheck(e, cs, related))
		default:
			h.Description = fmt.Sprintf("%s's %s in its own work: %d of %d requests that %s (%s) did so without a failing or slow downstream call.",
				svc, kindNoun(cs.Kind)+" "+starts(cs.Kind), cs.Count, total, what, pct)
			explain(e, &h, svc)
			if lg := topLog(e); lg != nil && topError(e, svc) == nil {
				h.Description += fmt.Sprintf(" Its most frequent %s log was %q (%d times).", strings.ToLower(lg.Level), lg.Message, lg.Count)
				h.EvidenceIDs = append(h.EvidenceIDs, lg.ExampleID)
			}
			r.RecommendedChecks = append(r.RecommendedChecks, selfCheck(e, cs))
		}
		h.Reasoning = reasoning(e, cs, h.Confidence)
		h.EvidenceIDs = dedupe(h.EvidenceIDs)
		r.Hypotheses = append(r.Hypotheses, h)
	}
	for _, ri := range e.Related {
		if ri.Relation == "caller" {
			r.RecommendedChecks = append(r.RecommendedChecks, fmt.Sprintf(
				"Incident #%d on %s, which calls %s, is probably a consequence of this one; check it clears when %s recovers.",
				ri.IncidentID, ri.Service, svc, svc))
		}
	}
	if e.Incident.Status == "resolved" {
		r.RecommendedChecks = append(r.RecommendedChecks, "Compare the traces above with requests after recovery to confirm what changed.")
	}

	r.Inconclusive = len(r.Hypotheses) == 0
	r.Summary = summary(e, r)
	r.RecommendedChecks = dedupe(r.RecommendedChecks)
	return r
}

func impact(e *Evidence) Statement {
	svc := e.Incident.Service
	var parts []string
	ids := []string{} // never null in JSON, even with no telemetry left
	if peak := peakWindow(e, func(w EvidenceWindow) float64 { return w.ErrorRate }); peak != nil && hasProblem(e, "errors") {
		s := fmt.Sprintf("error rate peaked at %s", incidents.Percent(peak.ErrorRate))
		if e.Baseline.ErrorRate != nil {
			s += fmt.Sprintf(" against a baseline of %s", incidents.Percent(*e.Baseline.ErrorRate))
		}
		parts = append(parts, s)
		ids = append(ids, peak.ID)
	}
	if peak := peakWindow(e, func(w EvidenceWindow) float64 { return deref(w.P95Ms) }); peak != nil && hasProblem(e, "latency") {
		s := fmt.Sprintf("p95 latency peaked at %s", ms(deref(peak.P95Ms)))
		if e.Baseline.P95Ms != nil {
			s += fmt.Sprintf(" against a baseline of %s", ms(*e.Baseline.P95Ms))
		}
		parts = append(parts, s)
		ids = append(ids, peak.ID)
	}
	unhealthy := 0
	for _, w := range e.Windows {
		if w.Unhealthy {
			unhealthy++
		}
	}
	text := fmt.Sprintf("%s was unhealthy in %d of %d windows of 30 seconds", svc, unhealthy, len(e.Windows))
	if len(parts) > 0 {
		text += ": " + strings.Join(parts, ", and ")
	}
	text += "."
	var affected []string
	for _, ri := range e.Related {
		affected = append(affected, fmt.Sprintf("%s (incident #%d)", ri.Service, ri.IncidentID))
		ids = append(ids, ri.ID)
	}
	if len(affected) > 0 {
		text += " Services in the same traces that also had incidents: " + strings.Join(affected, ", ") + "."
	}
	if len(e.Baseline.IDs) > 0 {
		ids = append(ids, e.Baseline.IDs[len(e.Baseline.IDs)-1])
	}
	return Statement{Text: text, EvidenceIDs: ids}
}

func summary(e *Evidence, r Report) string {
	svc := e.Incident.Service
	if r.Inconclusive {
		return fmt.Sprintf("%s was unhealthy, but the failing requests do not point to a cause. See the limitations.", svc)
	}
	h := r.Hypotheses[0]
	cs := causeFor(e, h)
	if cs == nil {
		return h.Description
	}
	blamed, text := svc, ""
	if cs.Where == "dependency" {
		blamed = cs.Dependency
		text = fmt.Sprintf("%s's %s most likely %s from %s (%s confidence): %s of its %s requests %s in calls to it.",
			svc, kindNoun(cs.Kind), comes(cs.Kind), cs.Dependency, h.Confidence, incidents.Percent(cs.Share), adjective(cs.Kind), failVerb(cs.Kind))
	} else {
		text = fmt.Sprintf("%s's %s most likely %s inside %s itself (%s confidence): %s of its %s requests had no failing or slow downstream call.",
			svc, kindNoun(cs.Kind), starts(cs.Kind), svc, h.Confidence, incidents.Percent(cs.Share), adjective(cs.Kind))
	}
	if rel := releaseOf(e, blamed); rel != nil {
		subject := "It"
		if blamed != svc {
			subject = blamed
		}
		text += fmt.Sprintf(" %s began to run version %s, %s.", subject, rel.Version, rel.when())
	}
	return text
}

// maxBrokenShare is how many of the requests blamed on a service itself may
// have spans missing before that blame stops being worth much.
const maxBrokenShare = 0.2

// confidence rates a cause by how much of the problem it explains, how
// many requests back it, and whether the blamed component can be seen.
func confidence(e *Evidence, cs Cause) string {
	n := countKind(e, cs.Kind)
	c := Low
	switch {
	case cs.Share >= 0.8 && n >= 20:
		c = High
	case cs.Share >= 0.5:
		c = Medium
	}
	if cs.Where == "self" && float64(cs.Broken) > maxBrokenShare*float64(cs.Count) {
		return Low // the call that failed may be among the missing spans
	}
	if c == High && (e.Truncated || (cs.Where == "dependency" && !cs.Instrumented) || e.Baseline.Windows < 3) {
		c = Medium
	}
	return c
}

func reasoning(e *Evidence, cs Cause, c string) string {
	n := countKind(e, cs.Kind)
	s := fmt.Sprintf("It accounts for %s of %d %s requests.", incidents.Percent(cs.Share), n, adjective(cs.Kind))
	switch {
	case c == High:
		s += " Nearly all the evidence points one way."
	case cs.Where == "self" && float64(cs.Broken) > maxBrokenShare*float64(cs.Count):
		s += fmt.Sprintf(" But %d of them have spans missing, so a failing call may be hidden.", cs.Broken)
	case cs.Where == "dependency" && !cs.Instrumented:
		s += " " + cs.Dependency + " is not instrumented, so the time or error inside it is seen only from outside."
	case n < 20:
		s += " The sample is small."
	case cs.Share < 0.8:
		s += " Other causes explain the rest."
	}
	return s
}

func dependencyCheck(e *Evidence, cs Cause, related map[string]RelatedIncident) string {
	if ri, ok := related[cs.Dependency]; ok {
		return fmt.Sprintf("Open incident #%d on %s and investigate it first; fixing it should clear this one.", ri.IncidentID, cs.Dependency)
	}
	if !cs.Instrumented {
		return fmt.Sprintf("Check %s directly (%s): look at query duration, locks and connection usage, which IncidentLens cannot see.", cs.Dependency, cs.Operation)
	}
	if g := topError(e, cs.Dependency); g != nil {
		return stackCheck(g)
	}
	return fmt.Sprintf("Check %s's health and recent changes; the %s calls to it are where requests %s.", cs.Dependency, cs.Operation, failVerb(cs.Kind))
}

func stackCheck(g *ErrorGroup) string {
	return fmt.Sprintf("Read the stack trace of %q in %s, and check the code it points to.", g.Name(), g.Service)
}

func selfCheck(e *Evidence, cs Cause) string {
	svc := e.Incident.Service
	if g := topError(e, svc); g != nil {
		return stackCheck(g)
	}
	// A release would have been seen, had there been one.
	changes := "recent configuration changes"
	if e.Version == "" {
		changes = "recent deploys or configuration changes"
	}
	if lg := topLog(e); lg != nil {
		return fmt.Sprintf("Read %s's %s logs around the incident, starting with %q, and check %s to %s.",
			svc, strings.ToLower(lg.Level), lg.Message, changes, svc)
	}
	return fmt.Sprintf("Profile %s's %s handler and check %s to %s.", svc, cs.Operation, changes, svc)
}

func causeIDs(cs Cause) []string {
	var ids []string
	for _, x := range cs.Examples {
		if x.CallID != "" {
			ids = append(ids, x.CallID)
		} else {
			ids = append(ids, x.ID)
		}
	}
	return ids
}

func causeFor(e *Evidence, h Hypothesis) *Cause {
	if len(h.EvidenceIDs) == 0 {
		return nil
	}
	for i := range e.Causes {
		for _, id := range causeIDs(e.Causes[i]) {
			if id == h.EvidenceIDs[0] {
				return &e.Causes[i]
			}
		}
	}
	return nil
}

func topLog(e *Evidence) *LogGroup {
	for i := range e.Logs {
		if e.Logs[i].Level == "ERROR" {
			return &e.Logs[i]
		}
	}
	if len(e.Logs) > 0 {
		return &e.Logs[0]
	}
	return nil
}

func peakWindow(e *Evidence, f func(EvidenceWindow) float64) *EvidenceWindow {
	var best *EvidenceWindow
	for i := range e.Windows {
		if best == nil || f(e.Windows[i]) > f(*best) {
			best = &e.Windows[i]
		}
	}
	return best
}

func countKind(e *Evidence, kind string) int {
	n := 0
	for _, cs := range e.Causes {
		if cs.Kind == kind {
			n += cs.Count
		}
	}
	return n
}

func hasProblem(e *Evidence, p string) bool {
	for _, x := range e.Problem {
		if x == p {
			return true
		}
	}
	return false
}

func kindNoun(kind string) string {
	if kind == "latency" {
		return "latency"
	}
	return "errors"
}

func comes(kind string) string {
	if kind == "latency" {
		return "comes"
	}
	return "come"
}

func starts(kind string) string {
	if kind == "latency" {
		return "starts"
	}
	return "start"
}

func adjective(kind string) string {
	if kind == "latency" {
		return "slow"
	}
	return "failed"
}

func failVerb(kind string) string {
	if kind == "latency" {
		return "spent most of their time"
	}
	return "failed"
}

func ms(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("%.2f s", v/1000)
	}
	if v < 10 {
		return fmt.Sprintf("%.1f ms", v)
	}
	return fmt.Sprintf("%.0f ms", v)
}

func deref(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}
