package gateway

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kannandreams/agent-workspace/internal/ledger"
)

type memLedger struct {
	mu  sync.Mutex
	evs []ledger.Event
}

func (m *memLedger) Append(src, typ string, data any) (ledger.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ev := ledger.Event{Seq: int64(len(m.evs) + 1), Source: src, Type: typ}
	m.evs = append(m.evs, ev)
	return ev, nil
}

func (m *memLedger) types() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, ev := range m.evs {
		out = append(out, ev.Type)
	}
	return out
}

const sseBody = `event: message_start
data: {"type":"message_start","message":{"model":"claude-sonnet-5","usage":{"input_tokens":100,"cache_creation_input_tokens":1000,"cache_read_input_tokens":5000,"output_tokens":1}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":400}}

event: message_stop
data: {"type":"message_stop"}

`

const jsonBody = `{"id":"msg_1","model":"claude-haiku-4-5","usage":{"input_tokens":10,"output_tokens":20}}`

func setup(t *testing.T, cfg Config) (*httptest.Server, *memLedger, *[]http.Header) {
	t.Helper()
	var seen []http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Clone())
		if strings.Contains(r.URL.RawQuery, "stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, sseBody)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, jsonBody)
	}))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	cfg.Upstream, cfg.UpstreamKey, cfg.SessionToken, cfg.Ledger = u, "sk-owner", "aw-session", led
	gw := httptest.NewServer(New(cfg))
	t.Cleanup(gw.Close)
	return gw, led, &seen
}

func post(t *testing.T, srv *httptest.Server, query, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+"/v1/messages"+query, strings.NewReader(`{"model":"claude-sonnet-5"}`))
	req.Header.Set("x-api-key", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestStreamingIsMeteredAndCredentialSwapped(t *testing.T) {
	gw, led, seen := setup(t, Config{})
	code, body := post(t, gw, "?stream", "aw-session")
	if code != 200 || !strings.Contains(body, "message_stop") {
		t.Fatalf("code=%d body=%q", code, body)
	}
	if got := (*seen)[0].Get("x-api-key"); got != "sk-owner" {
		t.Errorf("upstream saw key %q", got)
	}
	g := gw.Config.Handler.(*Gateway)
	tot := g.Totals()
	if tot.Tokens != 100+1000+400 {
		t.Errorf("tokens = %d", tot.Tokens)
	}
	// sonnet-5: 100*2 + 400*10 + 5000*0.2 + 1000*2*1.25 per MTok
	want := (100*2.0 + 400*10.0 + 5000*0.2 + 1000*2.5) / 1e6
	if math.Abs(tot.CostUSD-want) > 1e-12 {
		t.Errorf("cost = %v, want %v", tot.CostUSD, want)
	}
	if !contains(led.types(), ledger.BudgetConsumed) {
		t.Errorf("events = %v", led.types())
	}
}

func TestJSONIsMetered(t *testing.T) {
	gw, _, _ := setup(t, Config{})
	if code, _ := post(t, gw, "", "aw-session"); code != 200 {
		t.Fatalf("code=%d", code)
	}
	if tot := gw.Config.Handler.(*Gateway).Totals(); tot.Tokens != 30 {
		t.Errorf("tokens = %d", tot.Tokens)
	}
}

func TestRejectsWrongToken(t *testing.T) {
	gw, _, seen := setup(t, Config{})
	if code, _ := post(t, gw, "", "sk-owner"); code != http.StatusUnauthorized {
		t.Fatalf("code=%d", code)
	}
	if len(*seen) != 0 {
		t.Error("request reached upstream")
	}
}

func TestBudgetExhaustion(t *testing.T) {
	gw, led, _ := setup(t, Config{TokenBudget: 1000})
	if code, _ := post(t, gw, "?stream", "aw-session"); code != 200 {
		t.Fatalf("first request code=%d", code)
	}
	code, body := post(t, gw, "?stream", "aw-session")
	if code != http.StatusForbidden || !strings.Contains(body, "token budget exhausted") {
		t.Fatalf("code=%d body=%s", code, body)
	}
	if !contains(led.types(), ledger.BudgetExhausted) || !contains(led.types(), ledger.GatewayRejected) {
		t.Errorf("events = %v", led.types())
	}
}

func TestExpiry(t *testing.T) {
	gw, _, _ := setup(t, Config{ExpiresAt: time.Now().Add(-time.Second)})
	code, body := post(t, gw, "", "aw-session")
	if code != http.StatusForbidden || !strings.Contains(body, "expired") {
		t.Fatalf("code=%d body=%s", code, body)
	}
}

func TestRatesForPrefersLongestPrefix(t *testing.T) {
	if r, _ := RatesFor("claude-opus-5-5"); r.Input != 4 {
		t.Errorf("opus-5-5 input = %v", r.Input)
	}
	if r, _ := RatesFor("claude-opus-5"); r.Input != 5 {
		t.Errorf("opus-5 input = %v", r.Input)
	}
	if _, known := RatesFor("gpt-x"); known {
		t.Error("unknown model reported as known")
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
