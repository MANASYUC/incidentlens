package investigate

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Expected is the known answer for one service's incident in a demo
// scenario: where its failing or slow requests really went wrong.
type Expected struct {
	Where      string // "self" or "dependency"
	Dependency string
}

func (x Expected) String() string {
	if x.Where == "dependency" {
		return "calls to " + x.Dependency
	}
	return "its own work"
}

// GroundTruth holds the expected cause per scenario and service. It comes
// from what each scenario injects, not from any report, and it is never part
// of an evidence bundle, so no investigator can see it.
var GroundTruth = map[string]map[string]Expected{
	"payment_db_slowdown": {
		"payment":  {Where: "dependency", Dependency: "demo-db"},
		"checkout": {Where: "dependency", Dependency: "payment"},
	},
	"payment_outage": {
		"payment":  {Where: "self"},
		"checkout": {Where: "dependency", Dependency: "payment"},
	},
	"bad_release": {
		"payment":  {Where: "self"},
		"checkout": {Where: "dependency", Dependency: "payment"},
	},
	"inventory_slowdown": {
		"inventory": {Where: "self"},
		"checkout":  {Where: "dependency", Dependency: "inventory"},
	},
}

// Score is how one report did on one incident.
type Score struct {
	IncidentID int64
	Service    string
	Scenario   string // "" when the incident can't be graded
	Source     string // "evidence-only" or the model ID
	// Verdict is correct, wrong, inconclusive, failed or ungraded.
	Verdict  string
	Detail   string
	Problems int
	Warnings int
	Duration time.Duration
	Tokens   int
}

// Grade compares a report's first hypothesis with the known answer. It
// reads the hypothesis through its citations, not its wording: the cited
// spans belong to a cause in the bundle, and that cause is what is graded.
// So the same rule scores a fixed-format report and a model's prose.
func Grade(r Report, e *Evidence, want Expected) (verdict, detail string) {
	if len(r.Hypotheses) == 0 {
		return "inconclusive", "no hypothesis given"
	}
	cs := citedCause(r.Hypotheses[0], e)
	if cs == nil {
		return "wrong", "the first hypothesis cites no failing or slow request"
	}
	got := Expected{Where: cs.Where, Dependency: cs.Dependency}
	if got == want {
		return "correct", "blames " + got.String()
	}
	return "wrong", fmt.Sprintf("blames %s, expected %s", got, want)
}

// citedCause is the cause most of a hypothesis's cited spans belong to.
func citedCause(h Hypothesis, e *Evidence) *Cause {
	cited := map[string]bool{}
	for _, id := range h.EvidenceIDs {
		cited[id] = true
	}
	var best *Cause
	most := 0
	for i := range e.Causes {
		n := 0
		for _, x := range e.Causes[i].Examples {
			if cited[x.ID] || (x.CallID != "" && cited[x.CallID]) {
				n++
			}
		}
		if n > most {
			best, most = &e.Causes[i], n
		}
	}
	return best
}

// Evaluate grades the evidence-only report and every finished AI
// investigation for incidents that opened during exactly one demo scenario.
// Incidents outside any run, or spanning several, are listed as ungraded.
func Evaluate(ctx context.Context, pool *pgxpool.Pool, c *Collector, jobs *Jobs) ([]Score, error) {
	rows, err := pool.Query(ctx, `
		SELECT i.incident_id, s.name, coalesce(array_agg(DISTINCT r.scenario) FILTER (WHERE r.run_id IS NOT NULL), '{}')
		FROM incidents i JOIN services s USING (service_id)
		LEFT JOIN scenario_runs r ON r.started_at < i.last_window + interval '30 seconds'
		     AND coalesce(r.stopped_at, r.ends_at) > i.first_window
		GROUP BY i.incident_id, s.name ORDER BY i.incident_id`)
	if err != nil {
		return nil, err
	}
	type item struct {
		id        int64
		service   string
		scenarios []string
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.service, &it.scenarios); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var out []Score
	for _, it := range items {
		base := Score{IncidentID: it.id, Service: it.service, Source: "evidence-only", Verdict: "ungraded"}
		var want Expected
		known := false
		if len(it.scenarios) == 1 {
			base.Scenario = it.scenarios[0]
			want, known = GroundTruth[base.Scenario][it.service]
		}
		if !known {
			base.Detail = "no single known cause: no run, several runs, or a scenario without an expected incident"
			out = append(out, base)
			continue
		}
		start := time.Now()
		e, err := c.Collect(ctx, it.id)
		if err != nil {
			return nil, err
		}
		rep := Deterministic(e)
		s := base
		s.Duration = time.Since(start)
		s.Verdict, s.Detail = Grade(rep, e, want)
		s.Problems, s.Warnings = len(Validate(rep, e)), len(CheckNumbers(rep, e))
		out = append(out, s)

		list, err := jobs.List(ctx, it.id, 20)
		if err != nil {
			return nil, err
		}
		for _, inv := range list {
			if inv.State != "succeeded" && inv.State != "failed" {
				continue
			}
			full, err := jobs.Get(ctx, inv.ID)
			if err != nil {
				return nil, err
			}
			s := base
			s.Source = full.Model
			s.Problems, s.Warnings = len(full.Problems), len(full.Warnings)
			if full.DurationMs != nil {
				s.Duration = time.Duration(*full.DurationMs) * time.Millisecond
			}
			if full.InputTokens != nil && full.OutputTokens != nil {
				s.Tokens = *full.InputTokens + *full.OutputTokens
			}
			// A report that failed validation gets no credit for its answer.
			if full.State == "failed" || full.Report == nil || full.Evidence == nil {
				s.Verdict = "failed"
				if full.Error != nil {
					s.Detail = *full.Error
				}
			} else {
				s.Verdict, s.Detail = Grade(*full.Report, full.Evidence, want)
			}
			out = append(out, s)
		}
	}
	return out, nil
}
