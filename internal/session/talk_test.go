package session

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// A talk session (RFC 0019): no sandbox and no harness. The fake model first
// asks for the tool board.list, then answers with what the tool said; the
// fake tool service speaks MCP. The session's gateway meters both model
// calls and records the tool requests, as for any session.
func TestTalkSessionAsksTheModelAndCallsTools(t *testing.T) {
	var asked atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "sk-owner" {
			t.Errorf("the upstream got the key %q, not the owner's", r.Header.Get("x-api-key"))
		}
		var req struct {
			Model    string            `json:"model"`
			Messages []json.RawMessage `json:"messages"`
			Tools    []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if asked.Add(1) == 1 {
			if len(req.Tools) != 1 || req.Tools[0].Name != "board__list" {
				t.Errorf("tools offered %+v, want board__list", req.Tools)
			}
			io.WriteString(w, `{"model":"claude-haiku-4-5","stop_reason":"tool_use","usage":{"input_tokens":1000,"output_tokens":500},
				"content":[{"type":"text","text":"Let me look."},{"type":"tool_use","id":"t1","name":"board__list","input":{"column":"todo"}}]}`)
			return
		}
		last := string(req.Messages[len(req.Messages)-1])
		if !strings.Contains(last, "Write the post") || !strings.Contains(last, `"tool_use_id":"t1"`) {
			t.Errorf("the tool's result was not given back: %s", last)
		}
		io.WriteString(w, `{"model":"claude-haiku-4-5","stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":500},
			"content":[{"type":"text","text":"One story waits: Write the post."}]}`)
	}))
	defer up.Close()
	upURL, _ := url.Parse(up.URL)

	var called atomic.Int32
	tools := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tool-token" {
			t.Errorf("the tool service got %q", r.Header.Get("Authorization"))
		}
		// A tool service is an MCP server at <url>/mcp (RFC 0014).
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		var msg struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&msg)
		w.Header().Set("Mcp-Session-Id", "mcp-1")
		if msg.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if msg.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != "mcp-1" {
			t.Errorf("%s came without the MCP session", msg.Method)
		}
		var result string
		switch msg.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"board","version":"1"}}`
		case "tools/list":
			result = `{"tools":[{"name":"board.list","description":"List the board.","inputSchema":{"type":"object","properties":{"column":{"type":"string"}}}}]}`
		case "tools/call":
			called.Add(1)
			if msg.Params.Name != "board.list" || string(msg.Params.Arguments) != `{"column":"todo"}` {
				t.Errorf("called %s with %s", msg.Params.Name, msg.Params.Arguments)
			}
			result = `{"content":[{"type":"text","text":"Write the post"}]}`
		}
		// Answered as an event stream, as an MCP server may.
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message\ndata: "+`{"jsonrpc":"2.0","id":`+mustJSON(msg.ID)+`,"result":`+result+"}\n\n")
	}))
	defer tools.Close()

	home := t.TempDir()
	var out strings.Builder
	doc := "version: 1\nname: talk\nduration: 1m\nbudget: {cost_usd: 1}\n" +
		"agent: {harnesses: [talk], model: claude-haiku-4-5}\n" +
		"tools: {services: [{name: board, url: '" + tools.URL + "', token: tool-token}]}\n"
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, doc),
		Home:        home,
		Sandbox:     sandbox.Docker{}, // never created: a talk session has none
		GatewayAddr: "127.0.0.1:0",
		Upstream:    upURL,
		UpstreamKey: "sk-owner",
		Prompt:      "What waits on the board?",
		Stdio:       sandbox.Stdio{Out: &out, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeCompleted || res.Totals.Requests != 2 {
		t.Fatalf("result %+v; want completed with 2 metered model requests", res)
	}
	if called.Load() != 1 {
		t.Errorf("the tool was called %d times", called.Load())
	}
	var texts []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var e struct{ Type, Text string }
		json.Unmarshal([]byte(line), &e)
		texts = append(texts, e.Text)
	}
	if strings.Join(texts, "|") != "Let me look.|One story waits: Write the post." {
		t.Errorf("output %q", out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(Dir(home, res.ID), OutputFile)); !strings.Contains(string(b), "One story waits") {
		t.Errorf("%s holds %q", OutputFile, b)
	}
	seen := events(t, home, res.ID)
	var created Created
	seen[ledger.SessionCreated].Decode(&created)
	if created.Harness != TalkHarness || !strings.HasPrefix(created.Sandbox, "none") {
		t.Errorf("session.created %+v", created)
	}
	if _, ok := seen[ledger.ToolRequest]; !ok {
		t.Error("the gateway did not record the tool requests")
	}
	if _, ok := seen[ledger.SandboxReady]; !ok {
		t.Error("no sandbox.ready: the session did not get going")
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestToolNamesAreWhatTheModelTakes(t *testing.T) {
	for in, want := range map[string]string{
		"bluesky.post": "bluesky__post",
		"ask_owner":    "ask_owner",
		"a b/c":        "a_b_c",
	} {
		if got := modelName(in); got != want {
			t.Errorf("modelName(%q) = %q, want %q", in, got, want)
		}
	}
}

// An answer stopped by its length limit is not a completed session: a caller
// would take half an answer for a whole one.
func TestTalkAnswerCutOffIsAnError(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"stop_reason":"max_tokens","content":[{"type":"text","text":"The first half"}]}`)
	}))
	defer up.Close()
	var out strings.Builder
	code, err := newTalk(up.URL, "t", "", "m", nil).Exec(context.Background(), nil, nil,
		sandbox.Stdio{In: strings.NewReader("hi"), Out: &out})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "cut off") {
		t.Errorf("exit %d, error %v; want 1 and an error saying it was cut off", code, err)
	}
	if !strings.Contains(out.String(), "The first half") {
		t.Errorf("the text so far is missing from the output: %q", out.String())
	}
}
