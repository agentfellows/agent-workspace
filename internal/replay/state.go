// Package replay derives views of a session from its ledger. In M0 it only
// folds events into the current state; M2 adds timelines and summaries.
package replay

import (
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/session"
)

// Status is the lifecycle position of a session.
type Status string

const (
	StatusCreated Status = "created"
	StatusRunning Status = "running"
	StatusExpired Status = "expired"
	StatusEnded   Status = "ended"
)

// State is a session as seen through its ledger.
type State struct {
	ID         string
	Created    session.Created
	Status     Status
	CreatedAt  time.Time
	StartedAt  time.Time
	ExpiresAt  time.Time
	EndedAt    time.Time
	Totals     gateway.Totals
	Exhausted  bool
	Outcome    session.Outcome // empty for sessions recorded before outcomes existed
	ExitCode   *int            // the harness's exit code, once it has ended
	Error      string          // why the session could not run, for outcome error
	Unenforced []string
	LastEvent  ledger.Event
	EventCount int
}

// Apply folds one event into the state.
func (s *State) Apply(ev ledger.Event) {
	s.ID = ev.SessionID
	s.LastEvent = ev
	s.EventCount++
	switch ev.Type {
	case ledger.SessionCreated:
		_ = ev.Decode(&s.Created)
		s.Status, s.CreatedAt = StatusCreated, ev.Time
	case ledger.SessionStarted:
		var st session.Started
		_ = ev.Decode(&st)
		s.Status, s.StartedAt, s.ExpiresAt = StatusRunning, ev.Time, st.ExpiresAt
	case ledger.SessionExpired:
		s.Status = StatusExpired
	case ledger.SessionEnded:
		if s.Status != StatusExpired {
			s.Status = StatusEnded
		}
		s.EndedAt = ev.Time
		var e session.Ended
		if ev.Decode(&e) == nil {
			s.Outcome, s.ExitCode, s.Error = e.Outcome, e.ExitCode, e.Error
			if e.Requests > 0 || e.Tokens > 0 {
				s.Totals = e.Totals // final, including requests metered after the last budget.consumed
			}
		}
	case ledger.BudgetConsumed:
		var c gateway.Consumed
		if ev.Decode(&c) == nil {
			s.Totals = c.Totals
		}
	case ledger.BudgetExhausted:
		s.Exhausted = true
	case ledger.PolicyUnenforced:
		var p struct{ Policy string }
		if ev.Decode(&p) == nil {
			s.Unenforced = append(s.Unenforced, p.Policy)
		}
	}
}

// Fold builds state from a full event list.
func Fold(evs []ledger.Event) State {
	var s State
	for _, ev := range evs {
		s.Apply(ev)
	}
	return s
}

// Remaining is the time left, zero once expired or ended.
func (s State) Remaining(now time.Time) time.Duration {
	if s.Status != StatusRunning || s.ExpiresAt.IsZero() {
		return 0
	}
	if d := s.ExpiresAt.Sub(now); d > 0 {
		return d
	}
	return 0
}
