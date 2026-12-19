package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/session"
)

func TestWatchRendersLedger(t *testing.T) {
	st, err := ledger.OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, _ := st.Session("7K9PQ")
	l.Append("control-plane", ledger.SessionCreated, session.Created{
		Name: "checkout", Harness: "claude-code", Sandbox: "docker",
		Budget: manifest.Budget{Tokens: 1000, CostUSD: 5},
	})
	l.Append("control-plane", ledger.SessionStarted, session.Started{ExpiresAt: time.Now().Add(10 * time.Minute)})
	l.Append("gateway", ledger.BudgetConsumed, gateway.Consumed{
		Model: "claude-sonnet-5", Tokens: 900, CostUSD: 1.5,
		Totals: gateway.Totals{Requests: 1, Tokens: 900, CostUSD: 1.5},
	})
	w := NewWatch(st, "7K9PQ")
	m, _ := w.Update(w.poll())
	// A second poll finds nothing new and must not repeat events.
	m, _ = m.Update(m.(Watch).poll())
	out := m.View()
	for _, want := range []string{"checkout", "7K9PQ", "running", "900 / 1.0K", "$1.50 / $5.00", "requests 1", "budget.consumed"} {
		if !strings.Contains(out, want) {
			t.Errorf("view missing %q:\n%s", want, out)
		}
	}
	if w := m.(Watch); w.lastSeq != 3 || w.state.EventCount != 3 {
		t.Errorf("after two polls: lastSeq %d, %d events folded; want 3 and 3", w.lastSeq, w.state.EventCount)
	}
}

func TestWatchShowsAnIdleSession(t *testing.T) {
	st, err := ledger.OpenSQLite(filepath.Join(t.TempDir(), "aw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, _ := st.Session("IDLE1")
	l.Append("control-plane", ledger.SessionCreated, session.Created{Name: "warm", Harness: "claude-code", Sandbox: "docker"})
	l.Append("control-plane", ledger.SessionStarted, session.Started{ExpiresAt: time.Now().Add(10 * time.Minute)})
	l.Append("control-plane", ledger.SessionIdle, session.Idle{
		IdleUntil:  time.Now().Add(5 * time.Minute),
		LifeEndsAt: time.Now().Add(time.Hour),
	})
	w := NewWatch(st, "IDLE1")
	m, _ := w.Update(w.poll())
	out := m.View()
	if !strings.Contains(out, "◌ idle") {
		t.Errorf("an idle session should say so:\n%s", out)
	}
}
