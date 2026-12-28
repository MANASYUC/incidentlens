package investigate

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	percentRe  = regexp.MustCompile(`(\d+(?:\.\d+)?)\s?%`)
	durationRe = regexp.MustCompile(`(\d+(?:\.\d+)?)\s?(ms|s)\b`)
)

// CheckNumbers flags percentages and durations in a report's prose that
// match no value computed in the evidence. They are warnings, not
// failures: a model may round or combine numbers legitimately, but a number
// with no source is the commonest form of a confident, unsupported claim.
func CheckNumbers(r Report, e *Evidence) []Problem {
	pcts, durs := evidenceNumbers(e)
	var out []Problem
	check := func(field, text string) {
		for _, m := range percentRe.FindAllStringSubmatch(text, -1) {
			v, _ := strconv.ParseFloat(m[1], 64)
			if !near(v, pcts, tolerance(m[1], 0.05)) {
				out = append(out, Problem{Field: field, Message: fmt.Sprintf("%q matches no computed percentage", m[0])})
			}
		}
		for _, m := range durationRe.FindAllStringSubmatch(text, -1) {
			v, _ := strconv.ParseFloat(m[1], 64)
			if m[2] == "s" {
				v *= 1000
			}
			if !nearRel(v, durs, 0.06) {
				out = append(out, Problem{Field: field, Message: fmt.Sprintf("%q matches no computed duration", m[0])})
			}
		}
	}
	check("summary", r.Summary)
	check("observed_impact", r.ObservedImpact.Text)
	for i, h := range r.Hypotheses {
		check(fmt.Sprintf("hypotheses[%d]", i), h.Description+" "+h.Reasoning)
	}
	return out
}

// tolerance allows for rounding: "83%" may stand for 82.7%, "82.7%" may not
// stand for 81%.
func tolerance(s string, decimal float64) float64 {
	if strings.Contains(s, ".") {
		return decimal + 0.05
	}
	return 0.5 + 1e-9
}

func near(v float64, xs []float64, tol float64) bool {
	for _, x := range xs {
		if math.Abs(v-x) <= tol {
			return true
		}
	}
	return false
}

func nearRel(v float64, xs []float64, rel float64) bool {
	for _, x := range xs {
		if math.Abs(v-x) <= math.Max(rel*x, 0.5) {
			return true
		}
	}
	return false
}

// evidenceNumbers lists every percentage (0-100) and duration (ms) the
// bundle computed, including simple derived ones: shares of causes and
// the share of unhealthy windows.
func evidenceNumbers(e *Evidence) (pcts, durs []float64) {
	p := func(f float64) { pcts = append(pcts, f*100) }
	d := func(f *float64) {
		if f != nil {
			durs = append(durs, *f)
		}
	}
	p(e.Rules.MaxErrorRate)
	durs = append(durs, e.Rules.MaxP95Ms, 30_000)
	if e.Baseline.ErrorRate != nil {
		p(*e.Baseline.ErrorRate)
	}
	d(e.Baseline.P95Ms)
	if s := e.Silence; s != nil && s.CallsSince > 0 {
		failed := float64(s.FailedSince) / float64(s.CallsSince)
		p(failed)
		p(1 - failed)
	}
	unhealthy := 0
	for _, w := range e.Windows {
		p(w.ErrorRate)
		d(w.P95Ms)
		if w.Unhealthy {
			unhealthy++
		}
	}
	if len(e.Windows) > 0 {
		p(float64(unhealthy) / float64(len(e.Windows)))
	}
	for _, c := range e.Causes {
		p(c.Share)
		durs = append(durs, c.MedianCallMs)
		for _, x := range c.Examples {
			durs = append(durs, x.DurationMs)
			d(x.CallMs)
		}
	}
	for _, r := range e.Releases {
		p(share(r.Bad, r.Requests))
		p(share(r.PreviousBad, r.PreviousRequests))
	}
	for _, dep := range append(append([]Dependency{}, e.Dependencies...), e.Callers...) {
		d(dep.P95Ms)
		if dep.Calls > 0 {
			p(float64(dep.Errors) / float64(dep.Calls))
		}
	}
	pcts = append(pcts, 0, 100)
	return pcts, durs
}
