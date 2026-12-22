package investigate

import (
	"fmt"
	"strings"
)

// Problem is one way a report fails validation.
type Problem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (p Problem) String() string { return p.Field + ": " + p.Message }

var confidences = map[string]bool{Low: true, Medium: true, High: true}

// Validate checks a report against the evidence it was written from: the
// required fields are present, confidence labels are known, every hypothesis
// cites evidence, and every cited ID is in the bundle. A valid citation does
// not prove the reasoning is right; it only lets a reader check it.
func Validate(r Report, e *Evidence) []Problem {
	ids := e.IDs()
	var ps []Problem
	add := func(field, format string, args ...any) {
		ps = append(ps, Problem{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	cite := func(field string, cited []string) {
		for _, id := range cited {
			if !ids[id] {
				add(field, "cites %q, which is not in the evidence", id)
			}
		}
	}
	if strings.TrimSpace(r.Summary) == "" {
		add("summary", "is empty")
	}
	if strings.TrimSpace(r.ObservedImpact.Text) == "" {
		add("observed_impact", "is empty")
	}
	cite("observed_impact", r.ObservedImpact.EvidenceIDs)
	if len(r.Hypotheses) == 0 && !r.Inconclusive {
		add("hypotheses", "none given, but the report is not marked inconclusive")
	}
	for i, h := range r.Hypotheses {
		f := fmt.Sprintf("hypotheses[%d]", i)
		if strings.TrimSpace(h.Description) == "" {
			add(f, "description is empty")
		}
		if !confidences[h.Confidence] {
			add(f, "confidence %q is not low, medium or high", h.Confidence)
		}
		if len(h.EvidenceIDs) == 0 {
			add(f, "cites no evidence")
		}
		cite(f, h.EvidenceIDs)
	}
	return ps
}
