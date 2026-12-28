package gateway

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// told keeps what the gateway tells about tool calls, as "name worked".
type told struct {
	mu    sync.Mutex
	calls []string
	data  []ToolCall
}

func (t *told) tell(typ string, data any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := data.(ToolCall)
	t.calls, t.data = append(t.calls, c.Name+" "+c.Worked), append(t.data, c)
}

func (t *told) got() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.calls)
}

const askedInAStream = `event: message_start
data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":1}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t1","name":"Bash","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"rm secret\"}"}}

data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"t2","name":"Read","input":{}}}

data: {"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"t3","name":"Write","input":{}}}

data: {"type":"content_block_start","index":4,"content_block":{"type":"server_tool_use","id":"s1","name":"web_search","input":{}}}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}

data: {"type":"message_stop"}

`

func toolGateway(t *testing.T, answer string, cfg Config) (*Gateway, func(body string)) {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(answer, "{") {
			w.Header().Set("Content-Type", "application/json")
		} else {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		io.WriteString(w, answer)
	}))
	t.Cleanup(up.Close)
	cfg.Upstream, _ = url.Parse(up.URL)
	cfg.SessionToken = "tok"
	g := New(cfg)
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return g, func(body string) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+"/v1/messages", strings.NewReader(body))
		req.Header.Set("x-api-key", "tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != answer {
			t.Errorf("the answer was changed: %s", b)
		}
	}
}

func TestToolCallsAreToldWhenTheirResultsCome(t *testing.T) {
	inJSON := `{"model":"m","usage":{"input_tokens":1,"output_tokens":5},"content":[{"type":"text","text":"on it"},` +
		`{"type":"tool_use","id":"t1","name":"Bash","input":{}},{"type":"tool_use","id":"t2","name":"Read","input":{}},{"type":"tool_use","id":"t3","name":"Write","input":{}}]}`
	for name, answer := range map[string]string{"stream": askedInAStream, "json": inJSON} {
		var seen told
		g, call := toolGateway(t, answer, Config{Telemetry: seen.tell})
		call(`{"model":"m","messages":[{"role":"user","content":"go"}]}`)
		if got := seen.got(); len(got) != 0 {
			t.Errorf("%s: told before any result: %q", name, got)
		}
		// Two results, in the last message but one, and one still to come.
		const results = `{"model":"m","messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash"}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"no"},{"type":"tool_result","tool_use_id":"t2","content":"fine"}%s]},` +
			`{"role":"system","content":"by the way"}]}`
		// The answers to these ask for the same IDs again, so look at once.
		g.tools.answered(messagesOf(t, fmt.Sprintf(results, "")))
		if got := seen.got(); !slices.Equal(got, []string{"Bash no", "Read unknown"}) {
			t.Errorf("%s: %q", name, got)
		}
		g.tools.answered(messagesOf(t, fmt.Sprintf(results, `,{"type":"tool_result","tool_use_id":"t3","is_error":false}`)))
		if got := seen.got(); !slices.Equal(got, []string{"Bash no", "Read unknown", "Write yes"}) {
			t.Errorf("%s: %q", name, got)
		}
		if seen.data[0].Started.IsZero() {
			t.Errorf("%s: no start", name)
		}
	}
}

func messagesOf(t *testing.T, body string) []byte {
	t.Helper()
	_, rest, _ := strings.Cut(strings.TrimSuffix(body, "}"), `"messages":`)
	return []byte(rest)
}

// A request that brings a result is read on its way through, and a call whose
// result never comes is told when the turn is over.
func TestToolCallsThroughRequests(t *testing.T) {
	var seen told
	g, call := toolGateway(t, askedInAStream, Config{Telemetry: seen.tell})
	call(`{"model":"m","messages":[]}`)
	call(`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","is_error":false}]}]}`)
	if got := seen.got(); !slices.Equal(got, []string{"Read yes"}) {
		t.Fatalf("%q", got)
	}
	g.Idle()
	g.Drain(time.Second)
	got := seen.got()
	slices.Sort(got)
	if !slices.Equal(got, []string{"Bash unknown", "Read unknown", "Read yes", "Write unknown"}) {
		t.Fatalf("%q", got)
	}
}

func TestToolCallsAreNotInTheRecord(t *testing.T) {
	led := &memLedger{}
	_, call := toolGateway(t, askedInAStream, Config{Ledger: led})
	call(`{"model":"m","messages":[]}`)
	if got := led.types(); !slices.Equal(got, []string{"model.request", "budget.consumed"}) {
		t.Errorf("%q", got)
	}
}

func TestToolCallsAreBounded(t *testing.T) {
	var seen told
	calls := toolCalls{tell: seen.tell}
	for i := range maxOpenTools + 5 {
		calls.asked([]toolUse{{ID: fmt.Sprint(i), Name: strings.Repeat("é", 200)}}, time.Now())
	}
	calls.answered([]byte(`"not a list"`))
	calls.over()
	if len(seen.data) != maxOpenTools || len(seen.data[0].Name) != maxToolName {
		t.Errorf("%d calls, name of %d bytes", len(seen.data), len(seen.data[0].Name))
	}
}
