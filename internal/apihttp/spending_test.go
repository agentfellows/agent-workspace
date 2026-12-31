package apihttp

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// moving is a session of $1 that spends 10 cents in the middle of each of the
// first counts.
type moving struct {
	apps.Store
	spent float64
	calls int
}

func (m *moving) MaySpend(context.Context, string, float64) (float64, error) {
	return 1 - m.spent, nil
}

func (m *moving) Usage(context.Context, apps.UsageQuery) ([]aw.Usage, error) {
	if m.calls > 0 {
		m.calls--
		m.spent += 0.1
	}
	var u aw.Usage
	u.CostUSD = m.spent
	return []aw.Usage{u}, nil
}

func TestACallDuringTheCountRefusesNothingThatFits(t *testing.T) {
	for _, c := range []struct {
		calls  int
		cap    float64
		passes bool
	}{{0, 2, true}, {1, 2, true}, {3, 2, true}, {0, 1.9, false}, {3, 1.9, false}} {
		set := &Cap{Apps: &moving{calls: c.calls}, Live: func(context.Context, string) (map[string]float64, error) {
			return map[string]float64{"one": 1}, nil
		}}
		r := httptest.NewRequest("POST", "/v1/sessions", nil)
		r = r.WithContext(context.WithValue(r.Context(), callerKey{}, aw.App{Name: "site", CapUSD: c.cap}))
		if _, ok := set.SetAside(httptest.NewRecorder(), r, "two", 1); ok != c.passes {
			t.Errorf("%d calls under a cap of $%.2f: %v, want %v", c.calls, c.cap, ok, c.passes)
		}
	}
}
