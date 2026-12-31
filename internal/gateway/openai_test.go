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

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/upstream"
)

// openAI is a gateway in front of a stand-in for OpenAI, which answers with
// what is given and keeps the last request.
func openAI(t *testing.T, cfg Config, contentType, answer string) (g *Gateway, led *memLedger, got *http.Request, body *string) {
	t.Helper()
	got, body = new(http.Request), new(string)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got, *body = *r, string(b)
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(up.Close)
	cfg.Upstream, _ = url.Parse(up.URL)
	led = &memLedger{}
	cfg.Kind, cfg.UpstreamKey, cfg.SessionToken, cfg.Ledger = upstream.KindOpenAI, "owner", "s", led
	return New(cfg), led, got, body
}

func ask(g *Gateway, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer s")
	r.Header.Set("OpenAI-Project", "another")
	r.Header.Set("X-Codex-Turn-Metadata", "of the machine")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func events(evs ...string) string { return "data: " + strings.Join(evs, "\n\ndata: ") + "\n\n" }

const (
	openAIStart = `{"type":"response.created","response":{"model":"gpt-5.6-sol-2026-11-01","usage":null}}`
	openAIText  = `{"type":"response.output_text.delta","delta":"hello"}`
	openAIUsed  = `"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":600,"cache_write_tokens":300},"output_tokens":50,"output_tokens_details":{"reasoning_tokens":40}}`
	openAIEnd   = `{"type":"response.completed","response":{"model":"gpt-5.6-sol-2026-11-01",` + openAIUsed + `}}`
)

func TestOpenAIIsCounted(t *testing.T) {
	const whole = `{"model":"gpt-5.6-sol-2026-11-01","output":[],` + openAIUsed + `}`
	for what, c := range map[string]struct{ kind, answer string }{
		"a stream":            {"text/event-stream", events(openAIStart, openAIText, openAIEnd)},
		"a stream cut short":  {"text/event-stream", events(openAIStart, openAIText, strings.Replace(openAIEnd, "completed", "incomplete", 1))},
		"a stream that fails": {"text/event-stream", events(openAIStart, openAIText, strings.Replace(openAIEnd, "completed", "failed", 1))},
		"one piece":           {"application/json", whole},
	} {
		g, led, got, body := openAI(t, Config{}, c.kind, c.answer)
		w := ask(g, "POST", "/v1/responses?project=another", `{"model":"gpt-5.6-sol","stream":true,"service_tier":"priority","store":true,"client_metadata":{"machine":"x"},"input":"a <b>"}`)
		if w.Code != 200 || w.Body.String() != c.answer {
			t.Fatalf("%s: %d %s", what, w.Code, w.Body)
		}
		u, _ := led.last(ledger.BudgetConsumed).(Consumed)
		want := Usage{InputTokens: 100, CacheReadInputTokens: 600, CacheCreationInputTokens: 300, OutputTokens: 50}
		if u.Usage != want || u.UsageEstimated || u.PriceUnknown || u.Tokens != 450 {
			t.Errorf("%s: %+v", what, u)
		}
		if h := got.Header; h.Get("Authorization") != "Bearer owner" || h.Get("x-api-key") != "" || h.Get("OpenAI-Project") != "" || h.Get("X-Codex-Turn-Metadata") != "" || got.URL.RawQuery != "" {
			t.Errorf("%s: OpenAI was sent %v %v", what, got.URL, h)
		}
		if *body != `{"input":"a <b>","model":"gpt-5.6-sol","service_tier":"default","store":false,"stream":true}` {
			t.Errorf("%s: OpenAI was sent %s", what, *body)
		}
	}
}

// A long cache has a price of its own.
func TestOpenAILongCacheIsCounted(t *testing.T) {
	var u openAIUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":10,"output_tokens":1,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":9,"cache_write_tokens_details":{"ttl_30m_tokens":2,"ttl_12h_tokens":7}}}`), &u); err != nil {
		t.Fatal(err)
	}
	if got := u.usage(); got.InputTokens != 1 || got.CacheCreation == nil || *got.CacheCreation != (CacheCreation{Ephemeral5m: 2, Ephemeral1h: 7}) {
		t.Errorf("%+v", got)
	}
}

func TestOpenAIWithoutACount(t *testing.T) {
	for what, c := range map[string]struct {
		kind, answer string
		charged      bool
	}{
		"a stream that stops":          {"text/event-stream", events(openAIStart, openAIText), true},
		"a stream that fails half way": {"text/event-stream", events(openAIStart, openAIText, `{"type":"response.failed","response":{"usage":null}}`), true},
		"one piece":                    {"application/json", `{"model":"gpt-5.6-sol"}`, true},
		"no JSON":                      {"application/json", `hello`, true},
	} {
		g, led, _, _ := openAI(t, Config{}, c.kind, c.answer)
		ask(g, "POST", "/v1/responses", `{"model":"gpt-5.6-sol","stream":true,"max_output_tokens":7000,"input":"x"}`)
		u, ok := led.last(ledger.BudgetConsumed).(Consumed)
		if !ok || u.UsageEstimated != c.charged || (u.Usage.OutputTokens == 7000) != c.charged || (u.CostUSD > 0) != c.charged {
			t.Errorf("%s: %+v, want charged %v", what, u, c.charged)
		}
	}
}

// OpenAI answers 200 and then fails, as it does for an account without credits.
// The owner has to find the reason in the record.
func TestOpenAIFailsInsideAnAnswer(t *testing.T) {
	const (
		empty  = `{"type":"error","error":{"type":"insufficient_quota","message":"You have no credits remaining."}}`
		failed = `{"type":"response.failed","response":{"usage":null,"error":{"message":"You have no credits remaining."}}}`
		why    = "You have no credits remaining."
		silent = "the provider ended its answer with an error"
	)
	for what, c := range map[string]struct {
		kind, answer, why string
		charged           bool
	}{
		"both events":       {"text/event-stream", events(openAIStart, empty, failed), why, false},
		"only the last":     {"text/event-stream", events(openAIStart, failed), why, false},
		"an error alone":    {"text/event-stream", events(`{"type":"error"}`), silent, false},
		"without a reason":  {"text/event-stream", events(openAIStart, `{"type":"response.failed","response":{"usage":null}}`), silent, false},
		"one piece":         {"application/json", `{"model":"gpt-5.6-sol","usage":null,"output":[],"error":{"message":"You have no credits remaining."}}`, why, false},
		"half way":          {"text/event-stream", events(openAIStart, openAIText, failed), why, true},
		"half way, counted": {"text/event-stream", events(openAIStart, openAIText, `{"type":"response.failed","response":{`+openAIUsed+`,"error":{"message":"You have no credits remaining."}}}`), why, true},
	} {
		g, led, _, _ := openAI(t, Config{}, c.kind, c.answer)
		w := ask(g, "POST", "/v1/responses", `{"model":"gpt-5.6-sol","stream":true,"input":"x"}`)
		if w.Code != 200 || w.Body.String() != c.answer {
			t.Errorf("%s: the agent got %d %s", what, w.Code, w.Body)
		}
		f, isFailed := led.last(ledger.ModelFailed).(Failed)
		u, isCharged := led.last(ledger.BudgetConsumed).(Consumed)
		if isFailed == isCharged || isCharged != c.charged || f.Message+u.Failed != c.why || (g.Totals().CostUSD > 0) != c.charged {
			t.Errorf("%s: failed %+v, charged %+v", what, f, u)
		}
	}
}

// What OpenAI would do by itself passes no edge, and what it keeps is the
// owner's.
func TestOpenAIDoesNothingByItself(t *testing.T) {
	content := func(part string) string { return `"input":[{"role":"user","content":[` + part + `]}]` }
	for _, c := range []struct{ what, rest, refused string }{
		{"text", `"input":"hello"`, ""},
		{"nothing", `"input":null`, ""},
		{"the agent's tools", `"tools":[{"type":"function","name":"a"},{"type":"custom","name":"b"},{"type":"local_shell"},{"type":"apply_patch"},{"type":"tool_search"},{"type":"namespace","name":"n","tools":[{"type":"function","name":"c"}]}]`, ""},
		{"what Codex sends", `"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"x"}]},{"type":"reasoning","summary":[],"encrypted_content":"x"},{"type":"function_call","call_id":"1","name":"a","arguments":"{\"file_url\":\"x\"}"},{"type":"function_call_output","call_id":"1","output":"done"}],"include":["reasoning.encrypted_content"],"prompt_cache_key":"k","tool_choice":"auto","text":{"verbosity":"low"}`, ""},
		{"a picture in the request", content(`{"type":"input_image","image_url":"data:image/png;base64,AA=="}`), ""},
		{"a file in the request", content(`{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,AA=="}`), ""},
		{"not in the background", `"background":false,"previous_response_id":null`, ""},
		{"the ordinary cache", `"prompt_cache_options":{"ttl":"30m"}`, ""},

		{"web search", `"tools":[{"type":"function","name":"a"},{"type":"web_search"}]`, "web_search"},
		{"file search", `"tools":[{"type":"file_search","vector_store_ids":["v"]}]`, "file_search"},
		{"an MCP server", `"tools":[{"type":"mcp","server_label":"x","server_url":"https://x.test"}]`, "mcp"},
		{"a container", `"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]`, "code_interpreter"},
		{"a shell of OpenAI's", `"tools":[{"type":"shell","environment":{"type":"container_auto"}}]`, "shell"},
		{"pictures", `"tools":[{"type":"image_generation"}]`, "image_generation"},
		{"programs", `"tools":[{"type":"programmatic_tool_calling"}]`, "programmatic"},
		{"a tool without a type", `"tools":[{"name":"x"}]`, "tool type"},
		{"a hosted tool in a namespace", `"tools":[{"type":"namespace","name":"n","tools":[{"type":"web_search"}]}]`, "web_search"},
		{"a hosted tool in the conversation", `"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"mcp","server_url":"https://x.test"}]}]`, "mcp"},
		{"a hosted tool that a search found", `"input":[{"type":"tool_search_output","call_id":"1","tools":[{"type":"web_search"}]}]`, "web_search"},
		{"tools that are no list", `"tools":{"type":"web_search"}`, "not a list"},
		{"a picture from an address", content(`{"type":"input_image","image_url":"https://x.test/?secret"}`), "image_url"},
		{"a picture from an address, in an object", content(`{"type":"input_image","image_url":{"url":"https://x.test"}}`), "image_url"},
		{"a picture in a tool's result", `"input":[{"type":"function_call_output","call_id":"1","output":[{"type":"input_image","image_url":"https://x.test"}]}]`, "image_url"},
		{"a stored picture", content(`{"type":"input_image","file_id":"f"}`), "file_id"},
		{"a file from an address", content(`{"type":"input_file","file_url":"https://x.test"}`), "file_url"},
		{"content nobody knows yet", content(`{"type":"input_hologram"}`), "input_hologram"},
		{"a stored item", `"input":[{"type":"item_reference","id":"x"}]`, "item_reference"},
		{"a stored item without a type", `"input":[{"id":"x"}]`, "without a type"},
		{"a stored answer", `"previous_response_id":"resp_1"`, "previous_response_id"},
		{"a stored conversation", `"conversation":"conv_1"`, "conversation"},
		{"a stored prompt", `"prompt":{"id":"p"}`, `"prompt"`},
		{"an answer to compare with", `"prompt_cache_options":{"comparison_response_id":"resp_1"}`, "comparison_response_id"},
		{"work in the background", `"background":true`, "background"},
		{"a dearer cache", `"prompt_cache_options":{"ttl":"12h"}`, "12h"},
		{"a dearer cache for a part", content(`{"type":"input_text","text":"x","prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"}}`), "12h"},
		{"a field nobody knows yet", `"new_field":1`, "new_field"},
		{"a name given twice", `"tools":[{"type":"web_search"}],"tools":[]`, "twice"},
	} {
		g, led, got, _ := openAI(t, Config{}, "application/json", `{"model":"gpt-5.6-sol","usage":{"input_tokens":1,"output_tokens":1}}`)
		w := ask(g, "POST", "/v1/responses", `{"model":"gpt-5.6-sol",`+c.rest+`}`)
		if c.refused == "" {
			if w.Code != 200 || got.URL == nil {
				t.Errorf("%s: %d %s, want it to pass", c.what, w.Code, w.Body)
			}
		} else if w.Code != 403 || got.URL != nil || !strings.Contains(ErrorMessage(w.Body.Bytes()), c.refused) || led.last(ledger.GatewayRejected) == nil {
			t.Errorf("%s: %d %s, want it refused for %q", c.what, w.Code, w.Body, c.refused)
		}
	}
}

func TestOpenAIsPaths(t *testing.T) {
	g, _, _, _ := openAI(t, Config{}, "application/json", `{}`)
	for call, want := range map[string]int{
		"GET /v1/models": 200, "POST /v1/responses": 200,
		"GET /v1/responses": 403, "GET /v1/responses/resp_1": 403, "POST /v1/responses/compact": 403, "POST /v1/files": 403,
		"POST /v1/chat/completions": 403, "POST /v1/messages": 403, "POST /v1/messages/count_tokens": 403,
	} {
		method, path, _ := strings.Cut(call, " ")
		if w := ask(g, method, path, `{"model":"gpt-5.6-sol"}`); w.Code != want {
			t.Errorf("%s: %d, want %d", call, w.Code, want)
		}
	}
	other := New(Config{Upstream: g.cfg.Upstream, SessionToken: "s"})
	if w := ask(other, "POST", "/v1/responses", `{"model":"gpt-5.6-sol"}`); w.Code != 403 {
		t.Errorf("another provider's /v1/responses: %d", w.Code)
	}
}

func TestOpenAIBudgetAndModels(t *testing.T) {
	g, _, _, _ := openAI(t, Config{TokenBudget: 400, AllowedModels: []string{"gpt-5.6-sol"}}, "text/event-stream", events(openAIStart, openAIEnd))
	if w := ask(g, "POST", "/v1/responses", `{"model":"gpt-6-astra"}`); w.Code != 403 {
		t.Errorf("a model that is not allowed: %d", w.Code)
	}
	if w := ask(g, "POST", "/v1/responses", `{"model":"gpt-5.6-sol"}`); w.Code != 200 {
		t.Errorf("the first call: %d", w.Code)
	}
	if w := ask(g, "POST", "/v1/responses", `{"model":"gpt-5.6-sol"}`); w.Code != 403 || g.BudgetRejections() != 1 {
		t.Errorf("a call past the budget: %d", w.Code)
	}
}

func TestOpenAIToolCallsAreTold(t *testing.T) {
	var told []ToolCall
	item := func(rest string) string { return `{"type":"response.output_item.done","item":{` + rest + `}}` }
	g, _, _, _ := openAI(t, Config{Telemetry: func(_ string, data any) { told = append(told, data.(ToolCall)) }}, "text/event-stream",
		events(openAIStart, item(`"type":"function_call","call_id":"1","name":"exec_command"`), item(`"type":"local_shell_call","call_id":"2"`), item(`"type":"message","id":"3"`), openAIEnd))
	ask(g, "POST", "/v1/responses", `{"model":"gpt-5.6-sol","input":"x"}`)
	ask(g, "POST", "/v1/responses", `{"model":"gpt-5.6-sol","input":[{"type":"function_call","call_id":"1","name":"exec_command"},{"type":"function_call_output","call_id":"1","output":"x"},{"type":"local_shell_call_output","call_id":"2","output":"x"}]}`)
	if len(told) != 2 || told[0].Name != "local_shell" || told[1].Name != "exec_command" || told[1].Worked != WorkedUnknown {
		t.Errorf("%+v", told)
	}
}

func TestALongPromptCostsMore(t *testing.T) {
	p, err := ParsePrices("[[model]]\nprefix = \"gpt-\"\ninput = 1\noutput = 10\ncache_read = 0.1\n[[model]]\nprefix = \"claude-\"\ninput = 1\noutput = 10\ncache_read = 0.1\n", "", "")
	if err != nil {
		t.Fatal(err)
	}
	at, above := Usage{InputTokens: 72_000, CacheReadInputTokens: 200_000, OutputTokens: 1000}, Usage{InputTokens: 100_000, CacheReadInputTokens: 200_000, OutputTokens: 1000}
	for _, c := range []struct {
		model string
		u     Usage
		want  float64
	}{
		{"gpt-5.6-sol", at, 0.072 + 0.02 + 0.01},
		{"gpt-5.6-sol", above, 0.2 + 0.04 + 0.015},
		{"gpt-6-astra", above, 0.2 + 0.04 + 0.015},
		{"gpt-5.4-pro", above, 0.2 + 0.04 + 0.015},
		{"gpt-5.4-mini", above, 0.1 + 0.02 + 0.01},
		{"gpt-5", above, 0.1 + 0.02 + 0.01},
		{"claude-opus-5", above, 0.1 + 0.02 + 0.01},
	} {
		if got, _ := p.Cost(c.model, c.u); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: %v, want %v", c.model, got, c.want)
		}
	}
}

func TestOpenAIEffort(t *testing.T) {
	g, _, _, body := openAI(t, Config{Effort: "max"}, "application/json", `{}`)
	for _, c := range []struct{ request, want string }{
		{`{"model":"gpt-5.6-sol","reasoning":{"effort":"low","summary":"auto"}}`, `"reasoning":{"effort":"max","summary":"auto"}`},
		{`{"model":"gpt-5.5","reasoning":null}`, `"reasoning":{"effort":"xhigh"}`},
		{`{"model":"gpt-4.1"}`, `{"model":"gpt-4.1","service_tier"`},
	} {
		if ask(g, "POST", "/v1/responses", c.request); !strings.Contains(*body, c.want) {
			t.Errorf("%s: OpenAI was sent %s", c.request, *body)
		}
	}
}
