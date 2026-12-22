package investigate

import "testing"

func TestGradeReadsCitationsNotWording(t *testing.T) {
	e := evidence()
	e.Causes = []Cause{
		{Kind: "errors", Where: "self", Examples: []SpanExample{{ID: "span:a:1"}, {ID: "span:a:2"}}},
		{Kind: "errors", Where: "dependency", Dependency: "demo-db", Examples: []SpanExample{{ID: "span:b:1", CallID: "span:b:2"}}},
	}
	hyp := func(ids ...string) Report {
		return Report{Hypotheses: []Hypothesis{{Description: "the database, surely", Confidence: High, EvidenceIDs: ids}}}
	}
	want := Expected{Where: "self"}
	cases := []struct {
		name, verdict string
		r             Report
	}{
		{"cites the right cause, whatever the prose says", "correct", hyp("span:a:1", "log:abc")},
		{"cites the wrong cause", "wrong", hyp("span:b:2")},
		{"majority of citations decides", "correct", hyp("span:b:2", "span:a:1", "span:a:2")},
		{"cites no request", "wrong", hyp("log:abc")},
		{"no hypothesis", "inconclusive", Report{Inconclusive: true}},
	}
	for _, c := range cases {
		if got, detail := Grade(c.r, e, want); got != c.verdict {
			t.Errorf("%s: got %s (%s), want %s", c.name, got, detail, c.verdict)
		}
	}
}
