package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kannandreams/agent-workspace/internal/gateway"
	"github.com/kannandreams/agent-workspace/internal/ledger"
	"github.com/kannandreams/agent-workspace/internal/manifest"
	"github.com/kannandreams/agent-workspace/internal/session"
)

func TestWatchRendersLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l, _ := ledger.OpenJSONL(path, "7K9PQ")
	l.Append("control-plane", ledger.SessionCreated, session.Created{
		Name: "checkout", Harness: "claude-code", Sandbox: "docker",
		Budget: manifest.Budget{Tokens: 1000, CostUSD: 5},
	})
	l.Append("control-plane", ledger.SessionStarted, session.Started{ExpiresAt: time.Now().Add(10 * time.Minute)})
	l.Append("gateway", ledger.BudgetConsumed, gateway.Consumed{
		Model: "claude-sonnet-5", Tokens: 900, CostUSD: 1.5,
		Totals: gateway.Totals{Requests: 1, Tokens: 900, CostUSD: 1.5},
	})
	l.Close()

	w := NewWatch(path)
	m, _ := w.Update(w.poll())
	out := m.View()
	for _, want := range []string{"checkout", "7K9PQ", "running", "900 / 1.0K", "$1.50 / $5.00", "requests 1", "budget.consumed"} {
		if !strings.Contains(out, want) {
			t.Errorf("view missing %q:\n%s", want, out)
		}
	}
}
