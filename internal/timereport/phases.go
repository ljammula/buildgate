package timereport

import (
	"sort"
	"time"

	"buildgate/internal/request"
)

// Who a phase was waiting on.
const (
	WaitingOnPerson  = "person"
	WaitingOnFactory = "factory"
)

// PhaseTime is the time a request spent in one state, from its history.
type PhaseTime struct {
	State string `json:"state"`
	Start string `json:"start"`
	// End is empty for the state the request is in now, which has not ended;
	// it counts in no total.
	End     string  `json:"end,omitempty"`
	Seconds float64 `json:"seconds"`
	// WaitingOn is "person" for a state that waits for an operator's decision
	// and "factory" for one the factory is working in.
	WaitingOn string `json:"waiting_on"`
}

// waitsOnPerson reports whether a request in s waits for an operator: the
// four review gates, and quarantined and halted, which only a retry, a
// rejection or a cancel moves (the states `factoryd inbox` lists).
func waitsOnPerson(s request.State) bool {
	switch s {
	case request.StateSpecReview, request.StatePlanReview, request.StatePRReview,
		request.StateResumeReview, request.StateQuarantined, request.StateHalted:
		return true
	default:
		return false
	}
}

// phases reads a request's phases from its history: each transition starts
// the phase of its To state, which ends at the next transition. A finished
// state (done, closed, cancelled) starts no phase. The time before the first
// transition is not recorded and is not a phase.
func phases(req *request.Request) []PhaseTime {
	out := []PhaseTime{}
	for i, h := range req.History {
		if h.To.Finished() {
			continue
		}
		start := parseTs(h.At)
		if start.IsZero() {
			continue
		}
		p := PhaseTime{State: string(h.To), Start: h.At, WaitingOn: WaitingOnFactory}
		if waitsOnPerson(h.To) {
			p.WaitingOn = WaitingOnPerson
		}
		if i+1 < len(req.History) {
			if end := parseTs(req.History[i+1].At); !end.IsZero() {
				p.End = req.History[i+1].At
				p.Seconds = max(end.Sub(start).Seconds(), 0)
			}
		}
		out = append(out, p)
	}
	return out
}

// sumPhases totals the ended phases by who they waited on.
func sumPhases(ps []PhaseTime) (person, factory float64) {
	for _, p := range ps {
		if p.End == "" {
			continue
		}
		if p.WaitingOn == WaitingOnPerson {
			person += p.Seconds
		} else {
			factory += p.Seconds
		}
	}
	return person, factory
}

// PhaseSummary is one request's phases reduced to a row: the span from its
// first phase to the last ended one, the person and factory totals, and the
// seconds in each state.
type PhaseSummary struct {
	RequestID string
	State     string
	Span      float64
	Person    float64
	Factory   float64
	ByState   map[string]float64
}

// Summarise reduces rep's phases to a PhaseSummary.
func Summarise(rep *Report) PhaseSummary {
	s := PhaseSummary{RequestID: rep.RequestID, State: rep.State, ByState: map[string]float64{}}
	var first, last time.Time
	for _, p := range rep.Phases {
		if p.End == "" {
			continue
		}
		s.ByState[p.State] += p.Seconds
		st, en := parseTs(p.Start), parseTs(p.End)
		if first.IsZero() || st.Before(first) {
			first = st
		}
		if en.After(last) {
			last = en
		}
	}
	if !first.IsZero() {
		s.Span = max(last.Sub(first).Seconds(), 0)
	}
	s.Person, s.Factory = sumPhases(rep.Phases)
	return s
}

// Median is the median of vs (the mean of the middle two for an even count);
// 0 for none.
func Median(vs []float64) float64 {
	if len(vs) == 0 {
		return 0
	}
	c := append([]float64(nil), vs...)
	sort.Float64s(c)
	if n := len(c); n%2 == 0 {
		return (c[n/2-1] + c[n/2]) / 2
	}
	return c[len(c)/2]
}
