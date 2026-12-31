package gateway

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// OpenAI's Responses API (RFC 0038). The gateway does for it what it does for
// the Messages API: it reads what a call used from the answer, and lets
// through only requests in which OpenAI does nothing by itself.

const responsesPath = "/v1/responses"

// openAIFields are the fields a request may have. The others are refused by
// name, since a new one may cost money or reach the internet: background work,
// conversations kept in the owner's account, moderation by another model.
var openAIFields = []string{
	"client_metadata", "image", "include", "input", "instructions", "max_output_tokens", "max_tool_calls", "metadata", "model",
	"parallel_tool_calls", "prompt_cache_key", "prompt_cache_options", "prompt_cache_retention", "reasoning",
	"safety_identifier", "service_tier", "store", "stream", "stream_options", "temperature", "text", "tool_choice",
	"tools", "top_logprobs", "top_p", "truncation", "user",
}

// openAITools are the types of tool that the agent runs. The last only looks
// through the tools of the same request.
var openAITools = []string{"function", "custom", "local_shell", "apply_patch", "tool_search"}

// openAIItems are the parts a conversation may have: what was said and
// thought, and the calls of the tools above with their results.
var openAIItems = []string{
	"message", "reasoning", "compaction", "additional_tools", "tool_search_call", "tool_search_output",
	"function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output",
	"local_shell_call", "local_shell_call_output", "apply_patch_call", "apply_patch_call_output",
}

// openAIContent are the kinds of content that are in the request itself.
// A picture or a file is looked at further.
var openAIContent = []string{"input_text", "output_text", "text", "refusal", "summary_text", "reasoning_text", "input_image", "input_file"}

// openAISide returns why a Responses request may not go to OpenAI, or "" when
// it may.
func openAISide(body []byte) string {
	if err := oneMeaning(body); err != nil {
		return "the request is not one clear JSON object: " + err.Error()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return "the request is not one clear JSON object"
	}
	for name, v := range fields {
		if unset(v) || slices.Contains(openAIFields, name) || name == "background" && string(v) == "false" {
			continue
		}
		return fmt.Sprintf("%q is not allowed: OpenAI would act or keep something outside this session", shorten(name))
	}
	if options := object(fields["prompt_cache_options"]); options != nil {
		if !unset(options["comparison_response_id"]) {
			return `"comparison_response_id" is not allowed: it reads an answer kept in the owner's account`
		}
		if reason := dearCache(options); reason != "" {
			return reason
		}
	}
	if reason := hostedTool(fields["tools"]); reason != "" {
		return reason
	}
	if raw := fields["input"]; !unset(raw) && raw[0] != '"' {
		var items []map[string]json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return "the request's input is not a text or a list of objects"
		}
		for _, item := range items {
			if reason := storedItem(item); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// hostedTool returns why a list of tools is refused, or "".
func hostedTool(raw json.RawMessage) string {
	if unset(raw) {
		return ""
	}
	var tools []map[string]json.RawMessage
	if json.Unmarshal(raw, &tools) != nil {
		return "the request's tools are not a list of objects"
	}
	for _, t := range tools {
		kind := word(t["type"])
		if kind == "namespace" { // tools with a name in common
			if reason := hostedTool(t["tools"]); reason != "" {
				return reason
			}
		} else if !slices.Contains(openAITools, kind) {
			return fmt.Sprintf("the tool type %q is not allowed: OpenAI runs it, outside the session's network rules and budget", shorten(kind))
		}
	}
	return ""
}

// storedItem returns why an item of the conversation is refused, or "".
func storedItem(item map[string]json.RawMessage) string {
	kind := word(item["type"])
	if unset(item["type"]) && !unset(item["role"]) {
		kind = "message" // whose type may be left out
	}
	if !slices.Contains(openAIItems, kind) {
		return fmt.Sprintf("the input item %q is not allowed in this session", shorten(cmp.Or(kind, "without a type")))
	}
	// Tools can also be given in the middle of a conversation.
	if reason := hostedTool(item["tools"]); reason != "" {
		return reason
	}
	for _, name := range []string{"content", "output"} {
		raw := item[name]
		if unset(raw) || raw[0] == '"' {
			continue
		}
		var parts []map[string]json.RawMessage
		if json.Unmarshal(raw, &parts) != nil {
			return fmt.Sprintf("the %s of a %q is not a text or a list of objects", name, kind)
		}
		for _, part := range parts {
			if reason := storedContent(part); reason != "" {
				return reason
			}
		}
	}
	return ""
}

func storedContent(part map[string]json.RawMessage) string {
	if kind := word(part["type"]); !slices.Contains(openAIContent, kind) {
		return fmt.Sprintf("content of type %q is not allowed in this session", shorten(kind))
	}
	for _, name := range []string{"file_id", "file_url"} {
		if !unset(part[name]) {
			return fmt.Sprintf("%q is not allowed: OpenAI would get the content, outside the session's network rules. Send the content itself", name)
		}
	}
	if raw := part["image_url"]; !unset(raw) && !strings.HasPrefix(word(raw), "data:") {
		return `a picture's "image_url" must hold the picture: OpenAI would get an address by itself, outside the session's network rules`
	}
	return dearCache(object(part["prompt_cache_breakpoint"]))
}

// dearCache refuses the cache that costs twice as much to write.
func dearCache(options map[string]json.RawMessage) string {
	if ttl := options["ttl"]; !unset(ttl) && word(ttl) != "30m" {
		return fmt.Sprintf("a prompt cache of %s is not allowed: it costs more than the one of 30m", shorten(word(ttl)))
	}
	return ""
}

// settled sets what the owner decides in a request that openAISide let
// through: the ordinary speed and price, and nothing kept in their account.
// Codex describes itself and its machine in client_metadata, which the answer
// does not need.
func settled(body []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	fields["service_tier"] = json.RawMessage(`"default"`)
	fields["store"] = json.RawMessage("false")
	delete(fields, "client_metadata")
	return encode(fields)
}

// openAIHeaders are the headers of a request that go on to OpenAI. The others
// are dropped: some choose who is billed, and new ones may do anything.
var openAIHeaders = []string{
	"Accept", "Content-Length", "Content-Type", "User-Agent", "Originator", "X-Client-Request-Id",
	// Codex's, for a request that has its tools in the conversation.
	"X-Openai-Internal-Codex-Responses-Lite",
}

func keepOpenAIHeaders(h http.Header) {
	for name := range h {
		if !slices.Contains(openAIHeaders, name) {
			delete(h, name)
		}
	}
}

func unset(raw json.RawMessage) bool {
	s := string(bytes.TrimSpace(raw))
	return s == "" || s == "null"
}

// object is a JSON object's fields, nil when it is something else.
func object(raw json.RawMessage) map[string]json.RawMessage {
	var o map[string]json.RawMessage
	_ = json.Unmarshal(raw, &o)
	return o
}

// response is OpenAI's answer, whole or in the last event of a stream.
type response struct {
	Model  string       `json:"model"`
	Usage  *openAIUsage `json:"usage"`
	Output []openAIItem `json:"output"`
	Error  *apiError    `json:"error"`
}

type openAIUsage struct {
	Input   int64 `json:"input_tokens"` // the two below included
	Details struct {
		Cached  int64 `json:"cached_tokens"`
		Written int64 `json:"cache_write_tokens"`
		Kinds   *struct {
			Long int64 `json:"ttl_12h_tokens"`
		} `json:"cache_write_tokens_details"`
	} `json:"input_tokens_details"`
	Output int64 `json:"output_tokens"` // reasoning included
}

// usage is the same in the words of the Messages API, in which the record and
// the price table are written.
func (u openAIUsage) usage() Usage {
	d := u.Details
	out := Usage{
		InputTokens:              max(0, u.Input-d.Cached-d.Written),
		CacheReadInputTokens:     d.Cached,
		CacheCreationInputTokens: d.Written,
		OutputTokens:             u.Output,
	}
	if d.Kinds != nil && d.Kinds.Long > 0 {
		out.CacheCreation = &CacheCreation{Ephemeral5m: max(0, d.Written-d.Kinds.Long), Ephemeral1h: d.Kinds.Long}
	}
	return out
}

type openAIItem struct {
	Type   string `json:"type"`
	CallID string `json:"call_id"`
	Name   string `json:"name"`
}

// sawItem notes a call of the agent's tools.
func (m *meter) sawItem(i openAIItem) {
	if m.gotTools != nil && strings.HasSuffix(i.Type, "_call") && i.CallID != "" {
		m.tools = append(m.tools, toolUse{ID: i.CallID, Name: cmp.Or(i.Name, strings.TrimSuffix(i.Type, "_call"))})
	}
}

// openAILine reads a line of OpenAI's stream. The count comes only with its
// last event, so a stream without one is charged the guess.
func (m *meter) openAILine(data []byte) {
	var ev struct {
		Type     string     `json:"type"`
		Response *response  `json:"response"`
		Item     openAIItem `json:"item"`
		Error    *apiError  `json:"error"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	if ev.Response != nil && ev.Response.Model != "" {
		m.model = ev.Response.Model
	}
	switch ev.Type {
	case "response.output_item.done":
		m.sawItem(ev.Item)
		m.answering = true
	case "response.completed", "response.incomplete", "response.failed":
		m.tellTools()
		if ev.Type == "response.failed" {
			var reason *apiError
			if ev.Response != nil {
				reason = ev.Response.Error
			}
			m.fails(reason)
		}
		if ev.Response != nil && ev.Response.Usage != nil {
			m.usage, m.counted = ev.Response.Usage.usage(), true
			return
		}
		m.counted = ev.Type == "response.failed" && !m.answering
	case "error":
		m.counted = !m.answering // it failed before it began, and costs nothing
		m.fails(ev.Error)
	default:
		m.answering = m.answering || strings.HasSuffix(ev.Type, ".delta")
	}
}

// openAIBody reads an answer in one piece. It reports false when there is no
// count in it.
func (m *meter) openAIBody() bool {
	var r response
	if json.Unmarshal(m.body.Bytes(), &r) != nil {
		return false
	}
	m.model = r.Model
	for _, i := range r.Output {
		m.sawItem(i)
	}
	if r.Error != nil {
		m.fails(r.Error)
	}
	if r.Usage == nil {
		return r.Error != nil && len(r.Output) == 0 // it failed before it began
	}
	m.usage = r.Usage.usage()
	return true
}

// answeredItems is answered for a conversation in OpenAI's form. It does not
// say whether a call worked.
func (t *toolCalls) answeredItems(input json.RawMessage) {
	if t.tell == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.open) == 0 {
		return
	}
	var items []openAIItem
	if json.Unmarshal(input, &items) != nil {
		return
	}
	for i := len(items) - 1; i >= 0 && len(t.open) > 0; i-- {
		c, ok := t.open[items[i].CallID]
		if !ok || !strings.HasSuffix(items[i].Type, "_output") {
			continue
		}
		delete(t.open, items[i].CallID)
		c.Worked = WorkedUnknown
		t.tell(ToolCalled, c)
	}
}
