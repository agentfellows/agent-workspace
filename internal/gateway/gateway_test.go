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

	"github.com/agentfellows/agent-workspace/internal/ledger"
)

type memLedger struct {
	mu   sync.Mutex
	evs  []ledger.Event
	data []any
}

func (m *memLedger) Append(src, typ string, data any) (ledger.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ev := ledger.Event{Seq: int64(len(m.evs) + 1), Source: src, Type: typ}
	m.evs = append(m.evs, ev)
	m.data = append(m.data, data)
	return ev, nil
}

// last is the data of the latest event of a type.
func (m *memLedger) last(typ string) any {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.evs) - 1; i >= 0; i-- {
		if m.evs[i].Type == typ {
			return m.data[i]
		}
	}
	return nil
}

// soon reports whether an event of this type is recorded, now or in a moment:
// the gateway records some once it has sent the answer.
func (m *memLedger) soon(typ string) bool {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if contains(m.types(), typ) {
			return true
		}
	}
	return false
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
	if r, _ := BuiltinPrices().RatesFor("claude-opus-5-5"); r.Input != 4 {
		t.Errorf("opus-5-5 input = %v", r.Input)
	}
	if r, _ := BuiltinPrices().RatesFor("claude-opus-5"); r.Input != 5 {
		t.Errorf("opus-5 input = %v", r.Input)
	}
	if _, known := BuiltinPrices().RatesFor("gpt-x"); known {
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

func TestEdgeSecretIsRequiredWhenConfigured(t *testing.T) {
	srv, led, seen := setup(t, Config{EdgeSecret: "edge-secret"})
	call := func(path, secret, token, body string) int {
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		if secret != "" {
			req.Header.Set(EdgeSecretHeader, secret)
		}
		req.Header.Set("x-api-key", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	const model = `{"model":"claude-sonnet-5"}`
	// A valid session token is not enough without the edge secret.
	if got := call("/v1/messages", "", "aw-session", model); got != http.StatusUnauthorized {
		t.Errorf("no edge secret: status %d, want 401", got)
	}
	if got := call("/v1/messages", "wrong", "aw-session", model); got != http.StatusUnauthorized {
		t.Errorf("wrong edge secret: status %d, want 401", got)
	}
	// The edge secret is not enough without the session token.
	if got := call("/v1/messages", "edge-secret", "nope", model); got != http.StatusUnauthorized {
		t.Errorf("edge secret without a session token: status %d, want 401", got)
	}
	if len(*seen) != 0 {
		t.Fatalf("a refused request reached the upstream: %d", len(*seen))
	}
	if got := call("/v1/messages", "edge-secret", "aw-session", model); got != http.StatusOK {
		t.Errorf("edge secret and session token: status %d, want 200", got)
	}
	if h := (*seen)[0]; h.Get(EdgeSecretHeader) != "" || h.Get("x-api-key") != "sk-owner" {
		t.Errorf("upstream saw edge secret %q and key %q", h.Get(EdgeSecretHeader), h.Get("x-api-key"))
	}

	// Network events: only an edge can report them.
	const report = `{"allowed":[{"host":"registry.npmjs.org","port":443,"connections":2,"bytes_in":10,"bytes_out":5}],"blocked":[{"host":"pastebin.com","port":443,"reason":"not_allowed","count":1}]}`
	if got := call(EdgeEventsPath, "wrong", "", report); got != http.StatusUnauthorized {
		t.Errorf("events without the secret: status %d, want 401", got)
	}
	if got := call(EdgeEventsPath, "edge-secret", "", report); got != http.StatusNoContent {
		t.Errorf("events with the secret: status %d, want 204", got)
	}
	types := led.types()
	if !contains(types, ledger.NetworkAllowed) || !contains(types, ledger.NetworkBlocked) {
		t.Errorf("ledger has %v", types)
	}
}

func TestEdgeEventsPathIsNotSpecialWithoutAnEdge(t *testing.T) {
	// With no edge secret configured there is no edge, so the events path is
	// just another request that needs a session token.
	srv, led, _ := setup(t, Config{})
	req, _ := http.NewRequest("POST", srv.URL+EdgeEventsPath, strings.NewReader(`{"blocked":[{"host":"x.test"}]}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || contains(led.types(), ledger.NetworkBlocked) {
		t.Errorf("status %d, ledger %v", resp.StatusCode, led.types())
	}
}

func TestAllowedModels(t *testing.T) {
	gw, _, _ := setup(t, Config{AllowedModels: []string{"claude-sonnet-5", "claude-haiku-4-5"}})
	if code, _ := post(t, gw, "", "aw-session"); code != 200 {
		t.Fatalf("an allowed model was refused: %d", code)
	}

	gw, led, seen := setup(t, Config{AllowedModels: []string{"qwen2.5:7b"}})
	code, body := post(t, gw, "", "aw-session")
	if code != 403 || !strings.Contains(body, `model \"claude-sonnet-5\" is not allowed`) || !strings.Contains(body, "permission_error") {
		t.Fatalf("code=%d body=%s", code, body)
	}
	if len(*seen) != 0 {
		t.Error("a refused request reached the provider")
	}
	if got := led.types(); !contains(got, ledger.ModelRequest) || !contains(got, ledger.GatewayRejected) || contains(got, ledger.BudgetConsumed) {
		t.Errorf("events = %v", got)
	}
}

func TestOnlyTheModelsPathsAreForwarded(t *testing.T) {
	gw, _, seen := setup(t, Config{AllowedModels: []string{"claude-sonnet-5"}})
	call := func(method, path, body string) int {
		req, _ := http.NewRequest(method, gw.URL+path, strings.NewReader(body))
		req.Header.Set("x-api-key", "aw-session")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/messages/", "/v1/messages/batches", "/v1/../api/delete", "/v1//messages"} {
		if got := call("POST", path, `{"model":"other"}`); got != http.StatusForbidden {
			t.Errorf("POST %s: %d, want 403", path, got)
		}
	}
	if got := call("POST", "/v1/messages", `{"model":"other","MODEL":"claude-sonnet-5"}`); got != http.StatusForbidden {
		t.Errorf("a second MODEL hides the first: %d, want 403", got)
	}
	if len(*seen) != 0 {
		t.Errorf("%d refused requests reached the provider", len(*seen))
	}
	if got := call("POST", "/v1/messages/count_tokens", `{"model":"claude-sonnet-5"}`); got != http.StatusOK {
		t.Errorf("count_tokens: %d, want 200", got)
	}
	if got := call("GET", "/v1/models", ""); got != http.StatusOK {
		t.Errorf("models: %d, want 200", got)
	}
}

func TestUSD(t *testing.T) {
	for v, want := range map[float64]string{0: "$0.00", 5: "$5.00", 0.25: "$0.25", 0.002568: "$0.002568", 0.001: "$0.001", 0.0000004: "<$0.000001"} {
		if got := usd(v); got != want {
			t.Errorf("usd(%v) = %q, want %q", v, got, want)
		}
	}
}

func TestToolServices(t *testing.T) {
	var gotAuth, gotSession, gotKey, gotPath, gotBody string
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotSession, gotKey, gotPath = r.Header.Get("Authorization"), r.Header.Get(ToolSessionHeader), r.Header.Get("x-api-key"), r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		io.WriteString(w, `{"result":"ok"}`)
	}))
	defer svc.Close()
	u, _ := url.Parse(svc.URL + "/tools")
	gw, led, upstream := setup(t, Config{SessionID: "S1", ToolServices: []ToolService{{Name: "company", URL: u, Token: "svc-token"}},
		CostBudget: 0.000001})

	callTool := func(path string) (int, string) {
		req, _ := http.NewRequest("POST", gw.URL+path, strings.NewReader(`{"tool":"x"}`))
		req.Header.Set("Authorization", "Bearer aw-session")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// Spend the model budget first: tool calls are not model use and still go.
	post(t, gw, "", "aw-session")
	code, body := callTool("/tools/company/call")
	if code != 200 || body != `{"result":"ok"}` {
		t.Fatalf("tool call: %d %s", code, body)
	}
	if gotAuth != "Bearer svc-token" || gotSession != "S1" || gotKey != "" || gotPath != "/tools/call" || gotBody != `{"tool":"x"}` {
		t.Errorf("the service saw auth=%q session=%q x-api-key=%q path=%q body=%q", gotAuth, gotSession, gotKey, gotPath, gotBody)
	}
	if len(*upstream) != 1 {
		t.Errorf("the tool call reached the model provider")
	}
	if !led.soon(ledger.ToolRequest) {
		t.Errorf("no tool.request recorded: %v", led.types())
	}

	if code, _ := callTool("/tools/nope/call"); code != 404 {
		t.Errorf("unknown service: %d", code)
	}
	req, _ := http.NewRequest("POST", gw.URL+"/tools/company/call", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Errorf("wrong session token: %d", resp.StatusCode)
	}
}

func TestToolCallsStopWithTheClock(t *testing.T) {
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "{}") }))
	defer svc.Close()
	u, _ := url.Parse(svc.URL)
	gw, _, _ := setup(t, Config{ToolServices: []ToolService{{Name: "company", URL: u}}, ExpiresAt: time.Now().Add(-time.Second)})
	req, _ := http.NewRequest("GET", gw.URL+"/tools/company/tools", nil)
	req.Header.Set("Authorization", "Bearer aw-session")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 403 {
		t.Fatalf("after expiry: %v %v", resp.StatusCode, err)
	}
}

// A model call the upstream refuses, or cannot be reached for, is
// recorded with its reason, and the harness still gets the error.
func TestFailedModelCallsAreRecorded(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"message":"model \"qwen2.5:7b\" not found","type":"not_found"}}`)
	}))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	led := &memLedger{}
	gw := httptest.NewServer(New(Config{Upstream: u, UpstreamKey: "k", SessionToken: "aw-session", Ledger: led}))
	t.Cleanup(gw.Close)
	code, body := post(t, gw, "", "aw-session")
	if code != http.StatusNotFound || !strings.Contains(body, "not found") {
		t.Fatalf("the harness got code=%d body=%q", code, body)
	}
	f, ok := led.last(ledger.ModelFailed).(Failed)
	if !ok || f.Status != 404 || f.Message != `model "qwen2.5:7b" not found` || f.Model != "claude-sonnet-5" {
		t.Fatalf("model.failed = %+v (events %v)", f, led.types())
	}

	// An upstream that is not running.
	up.Close()
	if code, _ := post(t, gw, "", "aw-session"); code != http.StatusBadGateway {
		t.Fatalf("code=%d", code)
	}
	f, _ = led.last(ledger.ModelFailed).(Failed)
	if f.Status != http.StatusBadGateway || !strings.Contains(f.Message, "upstream error") {
		t.Fatalf("model.failed = %+v", f)
	}
}
