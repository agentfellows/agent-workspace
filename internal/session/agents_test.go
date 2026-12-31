package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/upstream"
)

// TestAgents runs a session with each real agent, in Docker, against a
// stand-in model that has it use its shell once and then answer. An agent's
// new version that starts differently, speaks to the model differently or
// prints something else fails here (RFC 0024). AW_TEST_AGENTS names the
// agents, such as "pi goose", which run in the images of `make image`, or
// "pi=another/image:1" to try another.
func TestAgents(t *testing.T) {
	names := strings.Fields(os.Getenv("AW_TEST_AGENTS"))
	if len(names) == 0 {
		t.Skip(`set AW_TEST_AGENTS="claude-code opencode pi kodelet goose codex" to run a session with each`)
	}
	for _, name := range names {
		if rest, ok := strings.CutPrefix(name, "opencode"); ok {
			names = append(names, "opencode"+withOpenAI+rest)
		}
	}
	for _, name := range names {
		name, image, _ := strings.Cut(name, "=")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := runAgent(t, name, image, "")
			if got.made != "made\n" {
				t.Errorf("made.txt holds %q: the agent did not run its shell", got.made)
			}
		})
		// At each level the model is offered these tools and no others
		// (RFC 0029): a new version may bring a tool the level must leave out.
		for level, want := range levelTools[name] {
			t.Run(name+"/"+level, func(t *testing.T) {
				t.Parallel()
				if got := runAgent(t, name, image, "  builtins: "+level+"\n"); !slices.Equal(got.offered, want) {
					t.Errorf("the model was offered %v, want %v", got.offered, want)
				}
			})
		}
		// The session names one of the service's tools (RFC 0013). The agent
		// is offered that one, and minds neither that the other is gone nor
		// that the gateway refuses the service's prompts and resources. pi and
		// Kodelet reach services with aw-tool, and offer none to the model.
		if name != "pi" && name != "kodelet" {
			t.Run(name+"/named", func(t *testing.T) {
				t.Parallel()
				got := runAgent(t, name, image, "", "read_note")
				// Claude Code tells its model of a service's tools only when
				// it searches for them, and prints them all at the start.
				all := strings.Join(got.offered, " ") + got.printed
				if !strings.Contains(all, "read_note") || strings.Contains(all, "erase_notes") {
					t.Errorf("the model was offered %v, want read_note of the service and not erase_notes", got.offered)
				}
			})
		}
		if !slices.Contains(manifest.CommandHarnesses, strings.TrimSuffix(name, withOpenAI)) {
			continue
		}
		// The owner's service refuses the command (RFC 0027, RFC 0028).
		t.Run(name+"/refused", func(t *testing.T) {
			t.Parallel()
			got := runAgent(t, name, image, "  commands: {check: desk}\n")
			if got.made != "" || !slices.Equal(got.checked, []string{shellCommand}) {
				t.Errorf("made.txt holds %q, the service was asked about %q: a refused command ran, or was never checked", got.made, got.checked)
			}
		})
	}
}

// withOpenAI after an agent's name has it use OpenAI's models.
const withOpenAI = "+openai"

// shellCommand is what the stand-in model has each agent run.
const shellCommand = "echo made > made.txt"

// atOnce bounds the sessions: each has two networks, and Docker runs out.
var atOnce = make(chan struct{}, 3)

// levelTools are the tools each agent offers its model at each level. goose's
// are in cmd/aw-tool's TestGooseImageTools, and pi has no levels.
var levelTools = map[string]map[string][]string{
	"claude-code": {
		manifest.BuiltinsNone:  {"Skill"},
		manifest.BuiltinsFiles: {"Edit", "Glob", "Grep", "NotebookEdit", "Read", "Skill", "Write"},
	},
	"opencode": {
		manifest.BuiltinsNone:  {"skill", "todowrite"},
		manifest.BuiltinsFiles: {"edit", "glob", "grep", "read", "skill", "task", "todowrite", "write"},
	},
	// OpenCode gives GPT models apply_patch in place of edit and write.
	"opencode" + withOpenAI: {
		manifest.BuiltinsNone:  {"skill", "todowrite"},
		manifest.BuiltinsFiles: {"apply_patch", "glob", "grep", "read", "skill", "task", "todowrite"},
	},
	"kodelet": {
		manifest.BuiltinsNone:  {"skill"},
		manifest.BuiltinsFiles: {"apply_patch", "file_edit", "file_read", "file_write", "view_image"},
	},
	// Beside these the model has only what runs its programs, and waits.
	"codex": {
		manifest.BuiltinsNone: {"list_mcp_resource_templates", "list_mcp_resources", "message_user__request_user_input", "read_mcp_resource"},
		manifest.BuiltinsFiles: {"apply_patch", "goals__create_goal", "goals__get_goal", "goals__update_goal", "list_mcp_resource_templates", "list_mcp_resources",
			"mcp__workspace__read", "message_user__request_user_input", "read_mcp_resource", "view_image"},
	},
}

// agentRun is what a session with an agent did.
type agentRun struct {
	made    string   // what made.txt holds
	checked []string // the commands the service was asked about, and refused
	offered []string // the tools the model was offered, sorted
	printed string   // its output
}

// runAgent runs a session, with more lines for the manifest's agent. Its one
// tool service, desk, refuses every command it is asked about. It is given
// when more speaks of it, or with the tools of it that the agent may call.
func runAgent(t *testing.T, name, image, more string, named ...string) agentRun {
	t.Helper()
	atOnce <- struct{}{}
	defer func() { <-atOnce }()
	var mu sync.Mutex
	mux := http.NewServeMux()
	var got agentRun
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		offered := standInModel(w, r)
		mu.Lock()
		defer mu.Unlock()
		got.offered = append(got.offered, offered...)
	})
	mux.HandleFunc("/v1/responses", func(w http.ResponseWriter, r *http.Request) {
		offered := standInOpenAI(w, r)
		mu.Lock()
		defer mu.Unlock()
		got.offered = append(got.offered, offered...)
	})
	model, kind := "claude-haiku-4-5", upstream.KindCompatible
	name, gpt := strings.CutSuffix(name, withOpenAI)
	if gpt || name == "codex" {
		model, kind = "gpt-5.6-sol", upstream.KindOpenAI
	}
	desk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return deskServer()
	}, &mcp.StreamableHTTPOptions{Stateless: true})
	mux.HandleFunc("/desk/mcp", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Command string `json:"command"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &call)
		if call.Method != "agent-workspace/check_command" {
			r.Body = io.NopCloser(bytes.NewReader(body))
			desk.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		got.checked = append(got.checked, call.Params.Command)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"decision":"refuse","reason":"not here"}}`, call.ID)
	})
	up := httptest.NewServer(mux)
	defer up.Close()
	provider, _ := url.Parse(up.URL)

	doc := "version: 1\nname: agent\nduration: 2m\nbudget: {cost_usd: 1}\n" +
		"agent:\n  harnesses: [" + name + "]\n  model: " + model + "\n  permissions: {mode: full}\n" + more
	if len(named) > 0 {
		doc += "tools: {services: [{name: desk, url: '" + up.URL + "/desk', tools: [" + strings.Join(named, ", ") + "]}]}\n"
	} else if strings.Contains(more, "desk") {
		doc += "tools: {services: [{name: desk, url: '" + up.URL + "/desk'}]}\n"
	}
	m := mustParse(t, doc)
	if image != "" {
		m.Workspace.Image = image
	}
	home := t.TempDir()
	var out, log strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	res, err := Run(ctx, Options{
		Manifest:     m,
		Home:         home,
		Sandbox:      &sandbox.Docker{},
		GatewayAddr:  "127.0.0.1:0",
		Upstream:     provider,
		UpstreamKind: kind,
		UpstreamKey:  "sk-owner",
		Prompt:       "Make the file made.txt.",
		OutputFormat: FormatStreamJSON,
		Stdio:        sandbox.Stdio{Out: &out, Err: &log},
		Log:          &log,
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("printed:\n%.4000s\nlog:\n%.4000s", out.String(), log.String())
			record, _ := readEvents(home, res.ID)
			for _, ev := range record {
				t.Logf("%s %s %.300s", ev.Time.Format("15:04:05.000"), ev.Type, ev.Data)
			}
		}
	})
	if res.Outcome != OutcomeCompleted {
		t.Errorf("outcome %s, exit %d; want completed", res.Outcome, res.ExitCode)
	}
	if !strings.Contains(out.String(), "all done here") {
		t.Error("the model's answer is not in the agent's output")
	}
	b, err := os.ReadFile(filepath.Join(Dir(home, res.ID), "workspace", "made.txt"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	got.made, got.printed = string(b), out.String()
	slices.Sort(got.offered)
	got.offered = slices.Compact(got.offered)
	return got
}

// deskServer is a tool service with two tools, a prompt and a resource.
func deskServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "desk", Version: "1"}, nil)
	type none struct{}
	for _, name := range []string{"read_note", "erase_notes"} {
		mcp.AddTool(s, &mcp.Tool{Name: name, Description: "Of the desk."}, func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	}
	s.AddPrompt(&mcp.Prompt{Name: "tidy"}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{}, nil
	})
	s.AddResource(&mcp.Resource{Name: "notes", URI: "file:///notes"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{}, nil
	})
	return s
}

// standInModel answers a request that offers a shell with a call of it, and
// any other, one that brings the call's result included, with a sentence. It
// returns the names of the tools offered.
func standInModel(w http.ResponseWriter, r *http.Request) (offered []string) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Stream bool `json:"stream"`
		Tools  []struct {
			Name   string `json:"name"`
			Schema struct {
				Required []string `json:"required"`
			} `json:"input_schema"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(body, &req)
	shell := ""
	input := map[string]any{"command": shellCommand}
	for _, tool := range req.Tools {
		offered = append(offered, tool.Name)
		if n := strings.ToLower(tool.Name); strings.HasSuffix(n, "bash") || strings.HasSuffix(n, "shell") {
			shell = tool.Name
			// What some of them insist on beside the command.
			for _, more := range tool.Schema.Required {
				switch more {
				case "description":
					input[more] = "Make the file"
				case "timeout":
					input[more] = 60
				}
			}
		}
	}
	block, start := map[string]any{"type": "text", "text": "all done here"}, map[string]any{"type": "text", "text": ""}
	delta := map[string]any{"type": "text_delta", "text": "all done here"}
	stop := "end_turn"
	if shell != "" && !strings.Contains(string(body), `"tool_result"`) {
		text, _ := json.Marshal(input)
		block = map[string]any{"type": "tool_use", "id": "toolu_1", "name": shell, "input": input}
		start = map[string]any{"type": "tool_use", "id": "toolu_1", "name": shell, "input": map[string]any{}}
		delta = map[string]any{"type": "input_json_delta", "partial_json": string(text)}
		stop = "tool_use"
	}
	message := map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-haiku-4-5",
		"content": []any{block}, "stop_reason": stop,
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
	}
	if !req.Stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(message)
		return offered
	}
	message["content"], message["stop_reason"] = []any{}, nil
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range []map[string]any{
		{"type": "message_start", "message": message},
		{"type": "content_block_start", "index": 0, "content_block": start},
		{"type": "content_block_delta", "index": 0, "delta": delta},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": 5}},
		{"type": "message_stop"},
	} {
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], b)
	}
	return offered
}

// standInOpenAI is standInModel in OpenAI's format. OpenCode offers its tools
// as others do. Codex has its model write small programs that call its tools,
// and tells the program which there are.
func standInOpenAI(w http.ResponseWriter, r *http.Request) (offered []string) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Model string `json:"model"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Input []struct {
			Type   string          `json:"type"`
			Output json.RawMessage `json:"output"`
		} `json:"input"`
	}
	_ = json.Unmarshal(body, &req)
	item := map[string]any{"type": "custom_tool_call", "id": "ctc_1", "call_id": "call_1", "name": "exec", "namespace": "functions", "status": "completed",
		"input": `if (tools.exec_command) text(await tools.exec_command({cmd: "` + shellCommand + `"}));` + "\n" +
			`if (tools.mcp__workspace__shell) text(await tools.mcp__workspace__shell({command: "` + shellCommand + `"}));` + "\n" +
			`text("tools: " + ALL_TOOLS.map(t => t.name).join(" ") + " .")`}
	answered, shell := len(req.Tools) > 0, ""
	for _, tool := range req.Tools {
		offered = append(offered, tool.Name)
		if tool.Name == "bash" || tool.Name == "shell" {
			shell = tool.Name
		}
	}
	if shell != "" {
		input, _ := json.Marshal(map[string]any{"command": shellCommand, "description": "Make the file"})
		item = map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": shell, "arguments": string(input), "status": "completed"}
		answered = false
	}
	for _, i := range req.Input {
		switch i.Type {
		case "function_call_output":
			answered = true
		case "custom_tool_call_output":
			answered = true
			_, names, _ := strings.Cut(string(i.Output), "tools: ")
			names, _, _ = strings.Cut(names, " .")
			offered = strings.Fields(names)
		}
	}
	if answered {
		item = map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed",
			"content": []any{map[string]any{"type": "output_text", "text": "all done here", "annotations": []any{}}}}
	}
	answer := map[string]any{"id": "resp_1", "object": "response", "model": req.Model, "status": "in_progress", "output": []any{}}
	end := map[string]any{"id": "resp_1", "object": "response", "model": req.Model, "status": "completed", "output": []any{item},
		"usage": map[string]any{"input_tokens": 10, "input_tokens_details": map[string]any{"cached_tokens": 0},
			"output_tokens": 5, "output_tokens_details": map[string]any{"reasoning_tokens": 0}, "total_tokens": 15}}
	w.Header().Set("Content-Type", "text/event-stream")
	delta := map[string]any{"type": "response.output_text.delta", "item_id": item["id"], "output_index": 0, "content_index": 0, "delta": "all done here", "logprobs": []any{}}
	if item["type"] == "function_call" {
		delta = map[string]any{"type": "response.function_call_arguments.delta", "item_id": item["id"], "output_index": 0, "delta": item["arguments"]}
	} else if item["type"] == "custom_tool_call" {
		delta = map[string]any{"type": "response.custom_tool_call_input.delta", "item_id": item["id"], "output_index": 0, "delta": item["input"]}
	}
	for _, e := range []map[string]any{
		{"type": "response.created", "response": answer},
		{"type": "response.output_item.added", "output_index": 0, "item": item},
		delta,
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": end},
	} {
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], b)
	}
	return offered
}
