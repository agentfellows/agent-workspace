package gateway

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

// recorded is what a store would give back of m.
func recorded(t *testing.T, m *memLedger) []ledger.Event {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	evs := append([]ledger.Event(nil), m.evs...)
	for i := range evs {
		b, err := json.Marshal(m.data[i])
		if err != nil {
			t.Fatal(err)
		}
		evs[i].Data = b
	}
	return evs
}

func same(a, b Totals) bool {
	return a.Requests == b.Requests && a.Tokens == b.Tokens && math.Abs(a.CostUSD-b.CostUSD) < 1e-9
}

func TestRecountAgreesWithTheGateway(t *testing.T) {
	gw, led, _ := setup(t, Config{AllowedModels: []string{"claude-sonnet-5"}})
	post(t, gw, "?stream", "aw-session")
	post(t, gw, "", "aw-session")
	// A model that is not allowed, which costs nothing.
	req, _ := http.NewRequest("POST", gw.URL+"/v1/messages", strings.NewReader(`{"model":"other","max_tokens":5}`))
	req.Header.Set("x-api-key", "aw-session")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	rc, err := Recount(recorded(t, led), nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := gw.Config.Handler.(*Gateway).Totals(); !same(rc.Used, want) || rc.Guessed != (Totals{}) || rc.Calls != 3 || rc.Refused != 0 {
		t.Errorf("recounted %+v; the gateway had %+v", rc, want)
	}
}

// aw is killed while a model answers: what the record says then must come to
// at least what the call really used.
func TestACallCutByACrashIsCountedHigh(t *testing.T) {
	answering, finish := make(chan struct{}), make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseStart+sseText("some of it"))
		w.(http.Flusher).Flush()
		close(answering)
		<-finish
		io.WriteString(w, `data: {"type":"message_delta","usage":{"output_tokens":900}}`+"\n\n")
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	g := New(Config{Upstream: u, SessionToken: "aw-session", Ledger: led})
	gw := httptest.NewServer(g)
	defer gw.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		body := `{"model":"claude-sonnet-5","max_tokens":1000,"messages":[{"role":"user","content":"` + strings.Repeat("word ", 60) + `"}]}`
		req, _ := http.NewRequest("POST", gw.URL+"/v1/messages", strings.NewReader(body))
		req.Header.Set("x-api-key", "aw-session")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	<-answering
	atCrash := recorded(t, led)
	close(finish)
	<-done
	for end := time.Now().Add(5 * time.Second); g.Totals().Requests == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}

	rc, err := Recount(atCrash, nil)
	if err != nil {
		t.Fatal(err)
	}
	used, guessed := rc.Used, rc.Guessed
	real := g.Totals()
	if real.Requests != 1 || used.Requests != 1 || used != guessed || used.Tokens < real.Tokens || used.CostUSD < real.CostUSD {
		t.Errorf("counted %+v, guessed %+v; really used %+v", used, guessed, real)
	}
}

func event(typ, data string) ledger.Event {
	return ledger.Event{Type: typ, Data: json.RawMessage(data)}
}

func TestRecountGuesses(t *testing.T) {
	request := func(data string) []ledger.Event { return []ledger.Event{event(ledger.ModelRequest, data)} }
	for _, tc := range []struct {
		name   string
		evs    []ledger.Event
		tokens int64
		cost   float64
	}{
		{"bytes at 3 a token, and the whole answer", request(`{"call":1,"model":"claude-sonnet-5","bytes":3001,"max_tokens":500}`),
			1001 + 500, (1001*4 + 500*10) / 1e6},
		{"no limit named", request(`{"call":1,"model":"claude-sonnet-5","bytes":0}`), unsaidAnswer, unsaidAnswer * 10 / 1e6},
		{"a limit nobody would keep", request(`{"call":1,"model":"claude-sonnet-5","max_tokens":9223372036854775807}`), maxAnswer, maxAnswer * 10 / 1e6},
		{"a call that failed", append(request(`{"call":1,"model":"m","bytes":9}`), event(ledger.ModelFailed, `{"call":1,"status":502}`)), 0, 0},
		{"another call's end", append(request(`{"call":2,"model":"claude-sonnet-5","max_tokens":10}`),
			event(ledger.BudgetConsumed, `{"call":1,"model":"claude-sonnet-5","tokens":7,"cost_usd":0.5}`)), 17, 0.5 + 100/1e6},
		// Asked for a cheap model, and answered by a dearer one before.
		{"the dearer model", append(request(`{"call":2,"model":"claude-haiku-4-5","max_tokens":1000}`),
			event(ledger.BudgetConsumed, `{"call":1,"model":"claude-sonnet-5","tokens":0,"cost_usd":0}`)), 1000, 10000 / 1e6},
		{"totals recorded out of order", []ledger.Event{
			event(ledger.BudgetConsumed, `{"call":2,"tokens":5,"cost_usd":2,"totals":{"requests":2,"tokens":8,"cost_usd":3}}`),
			event(ledger.BudgetConsumed, `{"call":1,"tokens":3,"cost_usd":1,"totals":{"requests":1,"tokens":3,"cost_usd":1}}`)}, 8, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc, err := Recount(tc.evs, nil)
			used := rc.Used
			if err != nil || used.Tokens != tc.tokens || math.Abs(used.CostUSD-tc.cost) > 1e-9 {
				t.Errorf("got %+v, %v; want %d tokens, $%v", used, err, tc.tokens, tc.cost)
			}
		})
	}
	if _, err := Recount([]ledger.Event{event(ledger.BudgetConsumed, `{"tokens":"many"}`)}, nil); err == nil {
		t.Error("an event that cannot be read was passed over")
	}
}

func TestWhatWasUsedBeforeCounts(t *testing.T) {
	gw, led, _ := setup(t, Config{TokenBudget: 100, Used: Totals{Requests: 3, Tokens: 100}})
	if code, body := post(t, gw, "", "aw-session"); code != http.StatusForbidden || !strings.Contains(body, "budget exhausted") {
		t.Errorf("a spent budget let a call through: %d %s", code, body)
	}
	if rc, err := Recount(recorded(t, led), nil); err != nil || rc.Refused != 1 {
		t.Errorf("the refusal is not counted: %+v, %v", rc, err)
	}
}
