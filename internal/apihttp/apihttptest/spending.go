package apihttptest

import (
	"math"
	"strings"
	"testing"
	"time"

	aw "github.com/agentfellows/agent-workspace/sdk/go"
)

// callCost is one model call of the stand-in agent: 1000 tokens in and 500 out
// of claude-haiku-4-5, at $1 and $5 a million.
const callCost = 0.0035

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// used waits until a session has made its model call.
func used(t *testing.T, c *aw.Client, id string) {
	t.Helper()
	for range 1000 {
		if st, err := c.Session(t.Context(), id); err != nil {
			t.Fatal(err)
		} else if st.Totals.Requests > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %s made no model call", id)
}

// Spending has an application spend up to its cap.
func Spending(t *testing.T, s Service) {
	ctx := t.Context()
	site, _ := s.app(t, "site", 0)
	setCap := func(usd float64) {
		t.Helper()
		if a, err := s.Owner.ChangeApp(ctx, "site", aw.ChangeAppRequest{CapUSD: &usd}); err != nil || a.CapUSD != usd {
			t.Fatalf("%+v, %v", a, err)
		}
	}
	setCap(3)
	sleep := aw.CreateSessionRequest{Manifest: plain, Prompt: "sleep", Labels: map[string]string{"customer": "c-81"}} // a budget of $1
	if _, err := site.CreateSession(ctx, aw.CreateSessionRequest{Manifest: strings.Replace(plain, "budget: {cost_usd: 1}\n", "budget: {tokens: 5}\n", 1), Prompt: "x"}); code(err) != aw.CodeInvalid {
		t.Errorf("with no budget in dollars: %v", err)
	}

	// Exactly as many as fit, however fast it asks.
	type answer struct {
		st  *aw.Session
		err error
	}
	answers := make(chan answer)
	for range 8 {
		go func() {
			st, err := site.CreateSession(ctx, sleep)
			answers <- answer{st, err}
		}()
	}
	var running []string
	for range 8 {
		if a := <-answers; a.err == nil {
			running = append(running, a.st.ID)
		} else if code(a.err) != aw.CodeSpendCap {
			t.Error(a.err)
		}
	}
	if len(running) != 3 {
		t.Fatalf("%d sessions of $1 under a cap of $3", len(running))
	}
	for _, id := range running {
		used(t, site, id)
	}

	// What a session did not use is free when it ends. What it used is not.
	if err := site.Revoke(ctx, running[0]); err != nil {
		t.Fatal(err)
	}
	wait(t, site, running[0])
	_, err := site.CreateSession(ctx, sleep)
	if code(err) != aw.CodeSpendCap || !strings.Contains(err.Error(), "$3.00 a month: $0.01 is spent, its running and waiting sessions may still spend $1.99, and this budget is $1.00") {
		t.Errorf("one more: %v", err)
	}
	setCap(3 + 3*callCost)
	again := sleep
	again.IdempotencyKey = "job-1"
	st := create(t, site, again)
	setCap(0.01) // lower than what is spent already
	if repeat, err := site.CreateSession(ctx, again); err != nil || repeat.ID != st.ID {
		t.Errorf("asking again for a session that is there: %+v, %v", repeat, err)
	}
	if owners := create(t, s.Owner, sleep); true { // has no cap
		running = append(running[1:], st.ID)
		for _, id := range append(running, owners.ID) {
			used(t, s.Owner, id)
			if err := s.Owner.Revoke(ctx, id); err != nil {
				t.Error(err)
			}
			wait(t, s.Owner, id)
		}
	}

	// A warm session sets a budget aside for each turn, and none in between.
	setCap(4*callCost + 1)
	warm := create(t, site, aw.CreateSessionRequest{Manifest: plain + "warm: {quiet: 5m}\n", Prompt: "one"})
	idle := func() {
		t.Helper()
		for range 1000 {
			if now, err := site.Session(ctx, warm.ID); err != nil {
				t.Fatal(err)
			} else if now.Status == aw.StatusIdle {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the warm session is never idle")
	}
	idle()
	turn := aw.CreateTurnRequest{Manifest: plain + "warm: {quiet: 5m}\n", Prompt: "sleep", IdempotencyKey: "turn-2"}
	if _, err := site.CreateTurn(ctx, warm.ID, turn); code(err) != aw.CodeSpendCap {
		t.Errorf("a turn that does not fit: %v", err)
	}
	setCap(5*callCost + 1)
	if now, err := site.CreateTurn(ctx, warm.ID, turn); err != nil || now.Turns != 2 {
		t.Fatalf("a turn that fits: %+v, %v", now, err)
	}
	if now, err := site.CreateTurn(ctx, warm.ID, turn); err != nil || !now.Replayed && now.Turns != 2 {
		t.Errorf("asking for it again: %+v, %v", now, err)
	}
	if _, err := site.CreateSession(ctx, sleep); code(err) != aw.CodeSpendCap {
		t.Errorf("beside the turn: %v", err)
	}
	used(t, site, warm.ID)
	if err := site.Revoke(ctx, warm.ID); err != nil {
		t.Error(err)
	}
	total := wait(t, site, warm.ID).Totals

	// Usage: 4 sessions of $0.0035, the warm one, and one of the owner's.
	today := time.Now().UTC().Format(time.DateOnly)
	theirs := 4*callCost + total.CostUSD
	for _, c := range []struct {
		who     string
		c       *aw.Client
		by      string
		groups  map[string]int // sessions
		cost    float64
		session int
	}{
		{"site", site, "", nil, theirs, 5},
		{"site", site, "day", map[string]int{today: 5}, theirs, 5},
		{"site", site, "model", map[string]int{"claude-haiku-4-5": 5}, theirs, 5},
		{"site", site, "label:customer", map[string]int{"c-81": 4, "": 1}, theirs, 5},
		{"the owner", s.Owner, "app", map[string]int{"site": 5, "": 1}, theirs + callCost, 6},
	} {
		rep, err := c.c.Usage(ctx, aw.UsageQuery{GroupBy: c.by})
		if err != nil {
			t.Fatal(err)
		}
		if !near(rep.Total.CostUSD, c.cost) || rep.Total.Sessions != c.session || len(rep.Groups) != len(c.groups) {
			t.Errorf("%s by %q: %+v, want $%v in %d sessions", c.who, c.by, rep, c.cost, c.session)
		}
		for _, g := range rep.Groups {
			if want, ok := c.groups[g.Group]; !ok || g.Sessions != want {
				t.Errorf("%s by %q: %+v", c.who, c.by, g)
			}
		}
	}
	if rep, err := site.Usage(ctx, aw.UsageQuery{From: "2020-01-01", To: today, GroupBy: "day"}); err != nil || rep.Total.Sessions != 0 || len(rep.Groups) != 0 {
		t.Errorf("before today: %+v, %v", rep, err)
	}
	for _, bad := range []aw.UsageQuery{{GroupBy: "weather"}, {GroupBy: `label:a"b`}, {From: "yesterday"}} {
		if _, err := site.Usage(ctx, bad); code(err) != aw.CodeInvalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}
