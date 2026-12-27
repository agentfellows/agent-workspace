// Package replay derives a session's current state from its ledger: its
// status, totals across turns, outcome and the policies left unenforced.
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
	// StatusIdle is a warm session between turns (RFC 0032).
	StatusIdle Status = "idle"
	// StatusWaiting is a shared session nobody has joined yet (RFC 0005).
	StatusWaiting Status = "waiting"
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
	EventCount int

	// A warm session's turns (RFC 0032): how many have started, when its
	// idle time and life run out, and the totals of the turns before the
	// current one, since each turn's budget.consumed counts its own.
	Turns      int
	Reason     string // why a warm session ended while idle
	IdleUntil  time.Time
	LifeEndsAt time.Time
	JoinBy     time.Time // when a shared session nobody has joined ends
	earlier    gateway.Totals
}

// Apply folds one event into the state.
func (s *State) Apply(ev ledger.Event) {
	s.ID = ev.SessionID
	s.EventCount++
	switch ev.Type {
	case ledger.SessionCreated:
		_ = ev.Decode(&s.Created)
		s.Status, s.CreatedAt = StatusCreated, ev.Time
	case ledger.SessionStarted:
		var st session.Started
		_ = ev.Decode(&st)
		s.Status, s.StartedAt, s.ExpiresAt, s.Turns = StatusRunning, ev.Time, st.ExpiresAt, 1
	case ledger.TurnStarted:
		var t session.TurnStarted
		if ev.Decode(&t) == nil {
			s.Status, s.ExpiresAt, s.Turns, s.IdleUntil = StatusRunning, t.ExpiresAt, t.Turn, time.Time{}
			s.earlier = s.Totals
		}
	case ledger.SessionIdle:
		var i session.Idle
		if ev.Decode(&i) == nil {
			s.Status, s.IdleUntil, s.LifeEndsAt = StatusIdle, i.IdleUntil, i.LifeEndsAt
		}
	case ledger.SessionWaiting:
		var w session.Waiting
		if ev.Decode(&w) == nil {
			s.Status, s.JoinBy = StatusWaiting, w.JoinBy
		}
	case ledger.SessionResumed:
		// Its status is what it was; its totals may have a guess in them.
		var r session.Resumed
		if ev.Decode(&r) == nil {
			s.Totals = r.Totals
		}
	case ledger.SessionExpired:
		s.Status = StatusExpired
	case ledger.SessionEnded:
		if s.Status != StatusExpired {
			s.Status = StatusEnded
		}
		s.EndedAt, s.IdleUntil = ev.Time, time.Time{}
		var e session.Ended
		if ev.Decode(&e) == nil {
			s.Outcome, s.ExitCode, s.Error, s.Reason = e.Outcome, e.ExitCode, e.Error, e.Reason
			if e.Requests > 0 || e.Tokens > 0 {
				s.Totals = e.Totals // final, including requests metered after the last budget.consumed
			}
		}
	case ledger.BudgetConsumed:
		var c gateway.Consumed
		if ev.Decode(&c) == nil {
			s.Totals = gateway.Totals{Requests: s.earlier.Requests + c.Totals.Requests,
				Tokens: s.earlier.Tokens + c.Totals.Tokens, CostUSD: s.earlier.CostUSD + c.Totals.CostUSD}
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
