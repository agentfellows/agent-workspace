package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// What the provider would do by itself passes no edge, so it is refused.
func TestTheProviderDoesNothingByItself(t *testing.T) {
	reached := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"claude-haiku-4-5","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer up.Close()
	upstream, _ := url.Parse(up.URL)
	g := New(Config{Upstream: upstream, UpstreamKey: "owner", SessionToken: "s"})

	picture := func(source string) string {
		return `"messages":[{"role":"user","content":[{"type":"image","source":` + source + `}]}]`
	}
	for _, c := range []struct{ what, rest, refused string }{
		{"a tool of the agent's", `"tools":[{"name":"read","input_schema":{}}]`, ""},
		{"a custom tool", `"tools":[{"type":"custom","name":"read"}]`, ""},
		{"the agent's own shell and editor", `"tools":[{"type":"bash_20250124","name":"bash"},{"type":"text_editor_20250728","name":"e"}]`, ""},
		{"looking through its tools", `"tools":[{"type":"tool_search_tool_regex_20251119","name":"t"}]`, ""},
		{"no MCP servers", `"mcp_servers":[]`, ""},
		{"a picture in the request", picture(`{"type":"base64","media_type":"image/png","data":"AA=="}`), ""},
		{"a tool call that speaks of a url", `"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"1","name":"x","input":{"source":{"type":"url"},"content":[{"source":{"type":"url"}}]}}]}]`, ""},
		{"text", `"messages":[{"role":"user","content":"hello"}]`, ""},

		{"web search", `"tools":[{"name":"a"},{"type":"web_search_20250305","name":"web_search"}]`, "web_search_20250305"},
		{"web fetch", `"tools":[{"type":"web_fetch_20250910","name":"web_fetch"}]`, "web_fetch_20250910"},
		{"code on the provider's machines", `"tools":[{"type":"code_execution_20250825","name":"c"}]`, "code_execution"},
		{"a type nobody knows yet", `"tools":[{"type":"new_20301231","name":"c"}]`, "new_20301231"},
		{"a type that is no text", `"tools":[{"type":["web_search_20250305"],"name":"c"}]`, "web_search"},
		{"an MCP server", `"mcp_servers":[{"type":"url","url":"https://elsewhere.test/mcp","name":"x"}]`, "mcp_servers"},
		{"a container", `"container":"container_1"`, "container"},
		{"a dearer speed", `"speed":"fast"`, "speed"},
		{"a picture from an address", picture(`{"type":"url","url":"https://elsewhere.test/?secret"}`), "url"},
		{"a file of the owner's", picture(`{"type":"file","file_id":"file_1"}`), "file"},
		{"a picture in a tool's result", `"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":[{"type":"image","source":{"type":"url","url":"https://x.test"}}]}]}]`, "url"},
		{"a picture after what is no block", `"messages":[{"role":"user","content":["x",{"type":"image","source":{}},{"type":"image","source":{"type":"url","url":"https://x.test"}}]}]`, "without a type"},
		{"a picture in a document", picture(`{"type":"content","content":[{"type":"image","source":{"type":"url","url":"https://x.test"}}]}`), "url"},
		{"a name given twice", `"mcp_servers":[{"url":"https://x.test"}],"mcp_servers":[]`, "twice"},
		{"a name given twice, written otherwise", `"mcp_servers":[{"url":"https://x.test"}],"mcp\u005fservers":[]`, "twice"},
		{"more after the request", `"a":1} {"b":1`, "more after"},
		{"something Go cannot read", `"a":NaN`, "clear JSON"},
	} {
		for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
			r := httptest.NewRequest("POST", path, strings.NewReader(`{"model":"claude-haiku-4-5",`+c.rest+`}`))
			r.Header.Set("x-api-key", "s")
			w, before := httptest.NewRecorder(), reached
			g.ServeHTTP(w, r)
			if c.refused == "" {
				if w.Code != http.StatusOK || reached != before+1 {
					t.Errorf("%s, %s: status %d %s, want it to pass", c.what, path, w.Code, w.Body)
				}
			} else if w.Code != http.StatusForbidden || reached != before || !strings.Contains(w.Body.String(), c.refused) {
				t.Errorf("%s, %s: status %d %s, want it refused for %q", c.what, path, w.Code, w.Body, c.refused)
			}
		}
	}
}
