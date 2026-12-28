package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

// hungUp sends a call to a gateway before the provider and hangs up on it as
// soon as the provider has it. The provider goes on when the gateway knows
// that the agent has gone.
func hungUp(t *testing.T, body string, provider http.HandlerFunc) (*Gateway, *memLedger) {
	t.Helper()
	got, gone := make(chan struct{}), make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(got)
		<-gone
		provider(w, r)
	}))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	g := New(Config{Upstream: u, SessionToken: "aw-session", Ledger: led})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		context.AfterFunc(r.Context(), func() { close(gone) })
		g.ServeHTTP(w, r)
	}))
	t.Cleanup(gw.Close)

	ctx, hangUp := context.WithCancel(context.Background())
	go func() {
		<-got
		hangUp()
	}()
	req, _ := http.NewRequestWithContext(ctx, "POST", gw.URL+"/v1/messages", strings.NewReader(body))
	req.Header.Set("x-api-key", "aw-session")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("the call was answered; it was to be hung up on")
	}
	<-gone
	return g, led
}

// An agent that hangs up before the answer starts must be charged what the
// provider charges, or it could spend past any budget.
func TestACallHungUpOnBeforeItsAnswerIsCharged(t *testing.T) {
	const streamed = `{"model":"claude-sonnet-5","stream":true,"max_tokens":1000}`
	for _, tc := range []struct {
		name, body string
		provider   http.HandlerFunc
		tokens     int64
	}{
		{"streamed", streamed, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"type\":\"ping\"}\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond) // the gateway meets a closed connection first
			io.WriteString(w, sseStart)
			w.(http.Flusher).Flush()
			<-r.Context().Done() // the gateway hangs up once it has the count
		}, 101},
		{"in one piece", `{"model":"claude-haiku-4-5","max_tokens":1000}`, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
			io.WriteString(w, jsonBody)
		}, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, led := hungUp(t, tc.body, tc.provider)
			if !g.drained(5 * time.Second) {
				t.Fatal("the call is still open")
			}
			c, ok := led.last(ledger.BudgetConsumed).(Consumed)
			if !ok || c.Tokens != tc.tokens || c.UsageEstimated || g.Totals().Tokens != tc.tokens {
				t.Errorf("charged %+v; want the provider's own count, %d (events %v)", c, tc.tokens, led.types())
			}
		})
	}
}

func TestACallHungUpOnAndRefusedIsNotCharged(t *testing.T) {
	g, led := hungUp(t, `{"model":"claude-sonnet-5","stream":true}`, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"message":"slow down"}}`)
	})
	if !g.drained(5 * time.Second) {
		t.Fatal("the call is still open")
	}
	if f, _ := led.last(ledger.ModelFailed).(Failed); f.Status != http.StatusTooManyRequests || g.Totals() != (Totals{}) {
		t.Errorf("failed %+v, charged %+v", f, g.Totals())
	}
}

// The count does not come before the session is over: the call is charged a
// guess, and the session's end does not wait for the provider.
func TestACallWithNoCountIsChargedAGuess(t *testing.T) {
	silent := func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	started := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	streamed := `{"model":"claude-sonnet-5","stream":true,"max_tokens":1000}`
	whole := `{"model":"claude-sonnet-5","max_tokens":1000}`
	in := func(body string) int64 { return int64(len(body)+2) / 3 }
	for _, tc := range []struct {
		name, body string
		provider   http.HandlerFunc
		tokens     int64
	}{
		{"streamed, no answer", streamed, silent, in(streamed)},
		{"streamed, no first event", streamed, started, in(streamed)},
		{"in one piece", whole, silent, in(whole) + 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, led := hungUp(t, tc.body, tc.provider)
			g.Idle()
			g.Drain(100 * time.Millisecond)
			c, ok := led.last(ledger.BudgetConsumed).(Consumed)
			if !ok || c.Tokens != tc.tokens || c.Model != "claude-sonnet-5" || !c.UsageEstimated || c.CostUSD == 0 {
				t.Errorf("charged %+v; want an estimate of %d tokens (events %v)", c, tc.tokens, led.types())
			}
			if rc, err := Recount(recorded(t, led), nil); err != nil || !same(rc.Used, g.Totals()) || rc.Guessed != (Totals{}) {
				t.Errorf("recounted %+v, %v; the gateway had %+v", rc, err, g.Totals())
			}
		})
	}
}
