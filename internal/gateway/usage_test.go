package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

const sseStart = `data: {"type":"message_start","message":{"model":"claude-sonnet-5","usage":{"input_tokens":100,"output_tokens":1}}}` + "\n\n"

func sseText(text string) string {
	return `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"` + text + `"}}` + "\n\n"
}

// A client that reads a whole reply and hangs up just before the provider's
// count must still be charged for it, or it could spend past any budget.
func TestAReplyCutOffBeforeItsCountIsCharged(t *testing.T) {
	sent := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // or this server never sees the client leave
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseStart+sseText(strings.Repeat("word ", 1200)))
		w.(http.Flusher).Flush()
		close(sent)
		<-r.Context().Done() // the count never comes: the client hangs up first
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	g := New(Config{Upstream: u, SessionToken: "aw-session", TokenBudget: 1000, Ledger: led})
	served := make(chan struct{})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(served) // deferred: the proxy panics when its client hangs up
		g.ServeHTTP(w, r)
	}))
	defer gw.Close()

	req, _ := http.NewRequest("POST", gw.URL+"/v1/messages", strings.NewReader(`{"model":"claude-sonnet-5","stream":true}`))
	req.Header.Set("x-api-key", "aw-session")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	<-sent
	if _, err := io.ReadFull(resp.Body, make([]byte, 6000)); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	<-served

	// 100 in, 1 counted at the start, and 6000 bytes at 3 a token.
	if got := g.Totals().Tokens; got != 100+1+2000 {
		t.Errorf("tokens = %d, want 2101", got)
	}
	if c, _ := led.last(ledger.BudgetConsumed).(Consumed); !c.UsageEstimated {
		t.Errorf("budget.consumed does not say its usage is estimated: %+v", c)
	}
	if g.blocked() == "" {
		t.Error("the budget is spent, but the next request would be let through")
	}
}

func TestMeterEstimatesOnlyWhatTheProviderDidNotCount(t *testing.T) {
	count := `data: {"type":"message_delta","usage":{"output_tokens":400}}` + "\n\n"
	tool := `data: {"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"123456"}}` + "\n\n"
	thinking := `data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"123456"}}` + "\n\n"
	for _, tc := range []struct {
		name, body string
		sse        bool
		output     int64
		estimated  bool
	}{
		{"counted", sseStart + sseText("hello") + count, true, 400, false},
		{"text after a count", sseStart + count + sseText("123456"), true, 402, true},
		{"tool call and thinking", sseStart + tool + thinking, true, 1 + 4, true},
		{"nothing written", sseStart, true, 1, false},
		{"whole JSON", jsonBody, false, 20, false},
		{"JSON cut off", jsonBody[:30], false, 10, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got Usage
			var estimated bool
			m := newMeter(io.NopCloser(strings.NewReader(tc.body)), tc.sse, Usage{}, func() {}, func(_ string, u Usage, e bool) { got, estimated = u, e })
			io.Copy(io.Discard, m)
			m.Close()
			if got.OutputTokens != tc.output || estimated != tc.estimated {
				t.Errorf("output %d, estimated %v; want %d, %v", got.OutputTokens, estimated, tc.output, tc.estimated)
			}
		})
	}
}
