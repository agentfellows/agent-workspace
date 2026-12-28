package appstest

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/apps"
	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// Event is a recorded event, for Usage.
type Event struct {
	Time time.Time
	Type string
	Data string
}

// Record is one session with everything that can say what it used.
var Record = []Event{
	{day(30), "session.created", `{"budget":{"Tokens":0,"CostUSD":2},"app":"site","labels":{"customer.id":"c-81"}}`},
	{day(30), "session.started", `{}`},
	{day(30), "budget.consumed", `{"model":"a","tokens":10,"cost_usd":0.1,"totals":{"requests":1,"tokens":10,"cost_usd":0.1}}`},
	{day(30), "budget.consumed", `{"model":"b","tokens":20,"cost_usd":0.2,"totals":{"requests":2,"tokens":30,"cost_usd":0.3}}`},
	{day(31), "budget.consumed", `{"model":"a","tokens":10,"cost_usd":0.1,"totals":{"requests":3,"tokens":40,"cost_usd":0.4}}`},
	// A crash cut a call short, and its cost is guessed.
	{day(31), "session.resumed", `{"guessed":{"requests":1,"tokens":5,"cost_usd":0.5},"totals":{"requests":4,"tokens":45,"cost_usd":0.9}}`},
	{day(31), "budget.consumed", `{"model":"a","tokens":10,"cost_usd":0.1,"totals":{"requests":5,"tokens":55,"cost_usd":1.0}}`},
	{day(31), "session.ended", `{"requests":5,"tokens":55,"cost_usd":1.0000000000000002,"outcome":"completed"}`},
}

func day(n int) time.Time { return time.Date(2026, 12, n, 23, 59, 0, 0, time.UTC) }

// Usage tests what a store with only Record in it, as a session, adds up.
func Usage(t *testing.T, s apps.Store) {
	t.Helper()
	all := apps.UsageQuery{From: day(1).Truncate(24 * time.Hour), To: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	with := func(change func(*apps.UsageQuery)) apps.UsageQuery { q := all; change(&q); return q }
	one := func(group string, requests int, tokens int64, cost float64) aw.Usage {
		return aw.Usage{Group: group, Sessions: 1, Totals: aw.Totals{Requests: requests, Tokens: tokens, CostUSD: cost}}
	}
	for _, c := range []struct {
		name string
		q    apps.UsageQuery
		want []aw.Usage
	}{
		{"all", all, []aw.Usage{one("", 5, 55, 1)}},
		{"by day", with(func(q *apps.UsageQuery) { q.By = apps.ByDay }), []aw.Usage{one("2026-12-30", 2, 30, 0.3), one("2026-12-31", 3, 25, 0.7)}},
		{"by model", with(func(q *apps.UsageQuery) { q.By = apps.ByModel }), []aw.Usage{one("", 1, 5, 0.5), one("a", 3, 30, 0.3), one("b", 1, 20, 0.2)}},
		{"by application", with(func(q *apps.UsageQuery) { q.By = apps.ByApp }), []aw.Usage{one("site", 5, 55, 1)}},
		{"by label", with(func(q *apps.UsageQuery) { q.By, q.Label = apps.ByLabel, "customer.id" }), []aw.Usage{one("c-81", 5, 55, 1)}},
		{"by a label it does not have", with(func(q *apps.UsageQuery) { q.By, q.Label = apps.ByLabel, "id" }), []aw.Usage{one("", 5, 55, 1)}},
		{"one day", with(func(q *apps.UsageQuery) { q.To = day(31).Truncate(24 * time.Hour) }), []aw.Usage{one("", 2, 30, 0.3)}},
		{"its application", with(func(q *apps.UsageQuery) { q.App = "site" }), []aw.Usage{one("", 5, 55, 1)}},
		{"another", with(func(q *apps.UsageQuery) { q.App = "desk" }), nil},
	} {
		got, err := s.Usage(t.Context(), c.q)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for i := range got { // sums of floating point numbers
			got[i].CostUSD = math.Round(got[i].CostUSD*1e9) / 1e9
		}
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(c.want)
		if string(g) != string(w) {
			t.Errorf("%s\n got %s\nwant %s", c.name, g, w)
		}
	}
}
