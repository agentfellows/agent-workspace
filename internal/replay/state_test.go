package replay

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/session"
)

var start = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// events makes a ledger of type and payload pairs, a minute apart.
func events(t *testing.T, pairs ...any) (evs []ledger.Event) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		data, err := json.Marshal(pairs[i+1])
		if err != nil {
			t.Fatal(err)
		}
		n := i / 2
		evs = append(evs, ledger.Event{Seq: int64(n + 1), SessionID: "S1", Type: pairs[i].(string),
			Time: start.Add(time.Duration(n) * time.Minute), Data: data})
	}
	return evs
}

func spent(requests int, tokens int64, usd float64) gateway.Totals {
	return gateway.Totals{Requests: requests, Tokens: tokens, CostUSD: usd}
}

func TestStatusFollowsTheEvents(t *testing.T) {
	later := start.Add(time.Hour)
	steps := []struct {
		event string
		data  any
		want  Status
	}{
		{ledger.SessionCreated, session.Created{Name: "demo"}, StatusCreated},
		{ledger.SessionWaiting, session.Waiting{JoinBy: later}, StatusWaiting},
		{ledger.SessionStarted, session.Started{ExpiresAt: later}, StatusRunning},
		{ledger.SessionIdle, session.Idle{Turn: 1, IdleUntil: later, LifeEndsAt: later}, StatusIdle},
		{ledger.SessionResumed, session.Resumed{}, StatusIdle}, // a restart changes no status
		{ledger.TurnStarted, session.TurnStarted{Turn: 2, ExpiresAt: later}, StatusRunning},
		{ledger.SessionExpired, nil, StatusExpired},
		{ledger.SessionEnded, session.Ended{Outcome: "x"}, StatusExpired}, // how it ended, not that it did
	}
	var s State
	for _, st := range steps {
		s.Apply(events(t, st.event, st.data)[0])
		if s.Status != st.want {
			t.Errorf("after %s: %s, want %s", st.event, s.Status, st.want)
		}
	}
	if s.ID != "S1" || s.Created.Name != "demo" || s.EventCount != len(steps) || s.Turns != 2 || !s.IdleUntil.IsZero() {
		t.Errorf("state %+v", s)
	}
}

func TestTotalsAddUpAcrossTurns(t *testing.T) {
	evs := events(t,
		ledger.SessionStarted, session.Started{},
		ledger.BudgetConsumed, gateway.Consumed{Totals: spent(1, 100, 1)},
		ledger.BudgetConsumed, gateway.Consumed{Totals: spent(2, 300, 2)}, // the turn's so far, not one call's
		ledger.TurnStarted, session.TurnStarted{Turn: 2},
		ledger.BudgetConsumed, gateway.Consumed{Totals: spent(1, 50, 0.5)},
	)
	if got, want := Fold(evs).Totals, spent(3, 350, 2.5); got != want {
		t.Errorf("two turns: %+v, want %+v", got, want)
	}
	resumed := append(slices.Clone(evs), events(t, ledger.SessionResumed, session.Resumed{Totals: spent(4, 400, 3)})...)
	if got, want := Fold(resumed).Totals, spent(4, 400, 3); got != want {
		t.Errorf("after a restart: %+v, want %+v", got, want)
	}
	ended := append(slices.Clone(evs), events(t, ledger.SessionEnded, session.Ended{Totals: spent(5, 500, 4)})...)
	if got, want := Fold(ended).Totals, spent(5, 500, 4); got != want {
		t.Errorf("ended: %+v, want its final totals %+v", got, want)
	}
	// One that ended with no totals keeps what was counted.
	silent := append(slices.Clone(evs), events(t, ledger.SessionEnded, session.Ended{})...)
	if got, want := Fold(silent).Totals, spent(3, 350, 2.5); got != want {
		t.Errorf("ended with none: %+v, want %+v", got, want)
	}
}

func TestHowItEndedAndWhatWasNotEnforced(t *testing.T) {
	code := 3
	s := Fold(events(t,
		ledger.SessionStarted, session.Started{},
		ledger.PolicyUnenforced, map[string]string{"policy": "network.egress"},
		ledger.PolicyUnenforced, map[string]string{"policy": "permissions"},
		ledger.BudgetExhausted, nil,
		ledger.SessionEnded, session.Ended{Outcome: "x", ExitCode: &code, Error: "why", Reason: session.EndQuiet},
	))
	if s.Status != StatusEnded || s.Outcome != "x" || s.ExitCode == nil || *s.ExitCode != 3 || s.Error != "why" || s.Reason != session.EndQuiet {
		t.Errorf("ended as %+v", s)
	}
	if !s.Exhausted || !slices.Equal(s.Unenforced, []string{"network.egress", "permissions"}) {
		t.Errorf("exhausted %v, unenforced %v", s.Exhausted, s.Unenforced)
	}
	if !s.EndedAt.Equal(start.Add(4 * time.Minute)) {
		t.Errorf("ended at %v", s.EndedAt)
	}
}

func TestRemaining(t *testing.T) {
	running := State{Status: StatusRunning, ExpiresAt: start.Add(time.Minute)}
	if got := running.Remaining(start); got != time.Minute {
		t.Errorf("running: %v", got)
	}
	if got := running.Remaining(start.Add(time.Hour)); got != 0 {
		t.Errorf("past its end: %v", got)
	}
	for _, s := range []State{{Status: StatusRunning}, {Status: StatusIdle, ExpiresAt: running.ExpiresAt}} {
		if got := s.Remaining(start); got != 0 {
			t.Errorf("%+v: %v", s, got)
		}
	}
}
