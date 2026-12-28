// Package incidents turns metric windows into service health and incidents.
//
// The detector judges each completed 30-second window:
//
//	unhealthy:    error rate above MaxErrorRate, or p95 above MaxP95Ms, with
//	              at least MinBad requests that failed or were slow
//	healthy:      otherwise
//	insufficient: fewer than MinRequests inbound requests, so no verdict
//
// A window with too few requests is first pooled with the quiet windows just
// before it, up to PoolWindows of them, so a low-traffic service is judged
// too, only more slowly. A window that changes after it was judged, because a
// slow request finished late, is judged again.
//
// An incident opens after OpenAfter consecutive unhealthy windows, moves to
// recovering on the first healthy window, reopens if it turns unhealthy
// again, and resolves after ResolveAfter consecutive healthy windows.
// Missing telemetry never counts as healthy, and a service that had steady
// traffic and then goes silent gets an incident of its own (silence.go).
package incidents

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/MANASYUC/incidentlens/internal/telemetry"
)

// Rules are the detection thresholds. The defaults are starting points to
// tune against recorded baseline traffic, not universal truths.
type Rules struct {
	MaxErrorRate float64 // e.g. 0.05 = 5%
	MaxP95Ms     float64 // e.g. 500
	// MaxP95ByService replaces MaxP95Ms for services that are slow by design.
	MaxP95ByService map[string]float64
	MinRequests     int           // fewer requests than this are not judged
	MinBad          int           // fewer failed or slow requests than this are not a problem
	PoolWindows     int           // how many windows a quiet service is judged over, at most
	OpenAfter       int           // consecutive unhealthy windows to open
	ResolveAfter    int           // consecutive healthy windows to resolve
	StaleAfter      time.Duration // no windows for this long means no_data
	// SilentAfter is how many requests have to be missing, at the service's
	// usual rate, before its silence counts as an incident.
	SilentAfter float64
}

// DefaultRules returns the starting thresholds: the ones from the project
// scope, plus MinBad and pooling (ADR 0011).
func DefaultRules() Rules {
	return Rules{MaxErrorRate: 0.05, MaxP95Ms: 500, MinRequests: 10, MinBad: 3, PoolWindows: 10,
		OpenAfter: 2, ResolveAfter: 3, StaleAfter: 2 * time.Minute, SilentAfter: 20}
}

// With returns the rules with other limits.
func (r Rules) With(maxErrorRate, maxP95Ms float64, maxP95ByService map[string]float64) Rules {
	r.MaxErrorRate, r.MaxP95Ms, r.MaxP95ByService = maxErrorRate, maxP95Ms, maxP95ByService
	return r
}

// For returns the rules as they apply to one service. A limit for "reports"
// also covers "reports@staging", unless that has one of its own.
func (r Rules) For(service string) Rules {
	name, _ := telemetry.SplitServiceKey(service)
	for _, key := range []string{service, name} {
		if v, ok := r.MaxP95ByService[key]; ok {
			r.MaxP95Ms = v
			break
		}
	}
	return r
}

// Window is one metric window for one service, or several quiet ones pooled.
type Window struct {
	Start        time.Time
	RequestCount int
	ErrorCount   int
	P95Ms        *float64
	// SlowCount is how many requests took longer than MaxP95Ms, or nil when
	// that was not counted.
	SlowCount *int
}

// ErrorRate is errors / requests, or 0 with no requests.
func (w Window) ErrorRate() float64 {
	if w.RequestCount == 0 {
		return 0
	}
	return float64(w.ErrorCount) / float64(w.RequestCount)
}

// Verdict is the result of judging one window.
type Verdict int

const (
	Insufficient Verdict = iota
	Healthy
	Unhealthy
)

func (v Verdict) String() string {
	return [...]string{"insufficient", "healthy", "unhealthy"}[v]
}

func parseVerdict(s *string) (Verdict, bool) {
	if s != nil {
		for _, v := range []Verdict{Insufficient, Healthy, Unhealthy} {
			if v.String() == *s {
				return v, true
			}
		}
	}
	return Insufficient, false
}

// Percent writes a share with at most one decimal: 0.05 is "5%".
func Percent(share float64) string {
	return strconv.FormatFloat(math.Round(share*1000)/10, 'f', -1, 64) + "%"
}

// Classify judges one window and explains why.
func (r Rules) Classify(w Window) (Verdict, string) {
	if w.RequestCount < r.MinRequests {
		return Insufficient, fmt.Sprintf("only %d requests (need %d)", w.RequestCount, r.MinRequests)
	}
	var over, few []string
	if er := w.ErrorRate(); er > r.MaxErrorRate {
		if w.ErrorCount >= r.MinBad {
			over = append(over, fmt.Sprintf("%s of requests failed (limit %s)", Percent(er), Percent(r.MaxErrorRate)))
		} else {
			few = append(few, fmt.Sprintf("%d of %d requests failed", w.ErrorCount, w.RequestCount))
		}
	}
	if w.P95Ms != nil && *w.P95Ms > r.MaxP95Ms {
		if w.SlowCount == nil || *w.SlowCount >= r.MinBad {
			over = append(over, fmt.Sprintf("p95 was %.0f ms (limit %.0f ms)", *w.P95Ms, r.MaxP95Ms))
		} else {
			few = append(few, fmt.Sprintf("%d of %d requests were slow", *w.SlowCount, w.RequestCount))
		}
	}
	switch {
	case len(over) > 0:
		return Unhealthy, strings.Join(over, " and ")
	case len(few) > 0:
		return Healthy, fmt.Sprintf("%s, too few to be a problem (need %d)", strings.Join(few, " and "), r.MinBad)
	}
	return Healthy, "within limits"
}

// Status values for incidents.
const (
	StatusOpen       = "open"
	StatusRecovering = "recovering"
	StatusResolved   = "resolved"
)

// State is the detector's memory for one service.
type State struct {
	ConsecutiveUnhealthy int
	ConsecutiveHealthy   int
	// Incident is the active (unresolved) incident status, or "" for none.
	Incident string
}

// Action is something the state machine decided, for the caller to persist.
type Action struct {
	Kind    string // opened, unhealthy, recovering, reopened, silent, resolved, closed
	Message string
}

// Step applies one verdict and returns the new state and any actions.
// It is pure, so the whole lifecycle can be unit-tested without a database.
func (r Rules) Step(s State, v Verdict, reason string) (State, []Action) {
	var acts []Action
	switch v {
	case Insufficient:
		return s, nil // no evidence either way: change nothing
	case Unhealthy:
		s.ConsecutiveUnhealthy++
		s.ConsecutiveHealthy = 0
		switch s.Incident {
		case "":
			if s.ConsecutiveUnhealthy >= r.OpenAfter {
				s.Incident = StatusOpen
				acts = append(acts, Action{"opened", fmt.Sprintf("%d consecutive unhealthy windows: %s", s.ConsecutiveUnhealthy, reason)})
			}
		case StatusOpen:
			acts = append(acts, Action{"unhealthy", reason})
		case StatusRecovering:
			s.Incident = StatusOpen
			acts = append(acts, Action{"reopened", "unhealthy again: " + reason})
		}
	case Healthy:
		s.ConsecutiveHealthy++
		s.ConsecutiveUnhealthy = 0
		switch s.Incident {
		case StatusOpen:
			s.Incident = StatusRecovering
			acts = append(acts, Action{"recovering", "first healthy window"})
			if s.ConsecutiveHealthy >= r.ResolveAfter { // only if ResolveAfter <= 1
				s.Incident = ""
				acts = append(acts, Action{"resolved", "healthy again"})
			}
		case StatusRecovering:
			if s.ConsecutiveHealthy >= r.ResolveAfter {
				s.Incident = ""
				acts = append(acts, Action{"resolved", fmt.Sprintf("%d consecutive healthy windows", s.ConsecutiveHealthy)})
			}
		}
	}
	return s, acts
}

// Health summarizes a state for display.
func (s State) Health() string {
	if s.Incident != "" || s.ConsecutiveUnhealthy > 0 {
		return "degraded"
	}
	return "healthy"
}
