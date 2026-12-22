// Package incidents turns metric windows into service health and incidents.
//
// The detector judges each completed 30-second window once:
//
//	insufficient: fewer than MinRequests inbound requests, so no verdict
//	unhealthy:    error rate above MaxErrorRate, or p95 above MaxP95Ms
//	healthy:      otherwise
//
// An incident opens after OpenAfter consecutive unhealthy windows, moves to
// recovering on the first healthy window, reopens if it turns unhealthy
// again, and resolves after ResolveAfter consecutive healthy windows.
// Missing telemetry never counts as healthy.
package incidents

import (
	"fmt"
	"time"
)

// Rules are the detection thresholds. The defaults are starting points to
// tune against recorded baseline traffic, not universal truths.
type Rules struct {
	MaxErrorRate float64       // e.g. 0.05 = 5%
	MaxP95Ms     float64       // e.g. 500
	MinRequests  int           // windows with fewer requests are not judged
	OpenAfter    int           // consecutive unhealthy windows to open
	ResolveAfter int           // consecutive healthy windows to resolve
	StaleAfter   time.Duration // no windows for this long means no_data
}

// DefaultRules returns the starting thresholds from the project scope.
func DefaultRules() Rules {
	return Rules{MaxErrorRate: 0.05, MaxP95Ms: 500, MinRequests: 10, OpenAfter: 2, ResolveAfter: 3, StaleAfter: 2 * time.Minute}
}

// Window is one metric window for one service.
type Window struct {
	Start        time.Time
	RequestCount int
	ErrorCount   int
	P95Ms        *float64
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

// Classify judges one window and explains why.
func (r Rules) Classify(w Window) (Verdict, string) {
	if w.RequestCount < r.MinRequests {
		return Insufficient, fmt.Sprintf("only %d requests (need %d)", w.RequestCount, r.MinRequests)
	}
	var reasons []string
	if er := w.ErrorRate(); er > r.MaxErrorRate {
		reasons = append(reasons, fmt.Sprintf("error rate %.1f%% > %.1f%%", er*100, r.MaxErrorRate*100))
	}
	if w.P95Ms != nil && *w.P95Ms > r.MaxP95Ms {
		reasons = append(reasons, fmt.Sprintf("p95 %.0f ms > %.0f ms", *w.P95Ms, r.MaxP95Ms))
	}
	if len(reasons) == 0 {
		return Healthy, "within thresholds"
	}
	msg := reasons[0]
	if len(reasons) > 1 {
		msg += " and " + reasons[1]
	}
	return Unhealthy, msg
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
	Kind    string // opened, unhealthy, recovering, reopened, resolved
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
