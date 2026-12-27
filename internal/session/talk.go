package session

// A talk session (RFC 0019): a conversation with no sandbox and no harness.
// agent-workspace itself asks the model, through the session's own gateway,
// and calls the session's tools, through the same gateway, until the model
// answers. Budgets, the model's usage, tool requests and the ledger are the
// gateway's, exactly as for a harness in a sandbox. Nothing runs on the host:
// a talk session has no shell and no files, so it suits an agent that only
// talks and uses tools, and starts in the time the model takes to answer.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/gateway"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

// TalkHarness is the harness name of a talk session.
const TalkHarness = "talk"

// talkMaxTurns bounds how many times the model is asked in one session, so
// a model that calls tools in a loop stops here rather than at its budget.
const talkMaxTurns = 40

// talkMaxTokens is the most a model answer may be, per turn.
const talkMaxTokens = 4096

// talk is a talk session's instance: it creates nothing and removes nothing;
// Exec is the conversation.
type talk struct {
	gatewayURL string
	token      string
	edgeSecret string
	model      string
	tools      []manifest.ToolService
	http       *http.Client
}

func newTalk(gatewayURL, token, edgeSecret, model string, tools []manifest.ToolService) *talk {
	return &talk{gatewayURL: gatewayURL, token: token, edgeSecret: edgeSecret, model: model, tools: tools, http: &http.Client{}}
}

func (t *talk) GatewayURL() string { return t.gatewayURL }

func (t *talk) Run(context.Context, string, map[string]string, io.Writer) error {
	return errors.New("a talk session has no shell: it cannot run setup commands")
}

func (t *talk) Remove(context.Context) error { return nil }

// Stop: a talk session runs no processes.
func (t *talk) Stop(context.Context) error { return nil }

func (t *talk) Refresh(context.Context) error { return nil }

// Enforced: nothing runs on the host, so there are no files to reach and no
// network but the gateway, which this instance alone calls, with the edge's
// secret as an edge would.
func (t *talk) Enforced() sandbox.Enforcement {
	return sandbox.Enforcement{FilesystemIsolation: true, NetworkEgressDeny: true, CredentialIsolation: true}
}

// message is one turn of the conversation, in the Messages API's shape.
type message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// block is a content block of a model's answer.
type block struct {
	Type  string          `json:"type"`
	Text  string          `json:"text,omitempty"`
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

// tool is a tool the model may call, and where it is served.
type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
	service     string
	mcpName     string
}

// Exec holds the conversation: the prompt from stdin, the answer to stdout as
// JSON lines, {"type":"text","text":...} for each text the model wrote, and
// the exit code 0 when the model answered. An answer cut off by its length
// limit is an error: the text so far is printed, but it is not whole.
func (t *talk) Exec(ctx context.Context, _ []string, _ map[string]string, stdio sandbox.Stdio) (int, error) {
	if stdio.In == nil {
		return 2, errors.New("a talk session needs a prompt")
	}
	prompt, err := io.ReadAll(stdio.In)
	if err != nil {
		return 2, err
	}
	out := stdio.Out
	if out == nil {
		out = io.Discard
	}
	tools, sessions, err := t.listTools(ctx)
	if err != nil {
		return 1, err
	}
	conv := []message{{Role: "user", Content: string(prompt)}}
	for turn := 0; turn < talkMaxTurns; turn++ {
		answer, stop, err := t.ask(ctx, conv, tools)
		if err != nil {
			return 1, err
		}
		var calls []block
		for _, b := range answer {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					line, _ := json.Marshal(map[string]string{"type": "text", "text": b.Text})
					fmt.Fprintf(out, "%s\n", line)
				}
			case "tool_use":
				calls = append(calls, b)
			}
		}
		conv = append(conv, message{Role: "assistant", Content: answer})
		if stop == "max_tokens" || stop == "model_context_window_exceeded" {
			// What the model wrote is in the output, but it is not a whole answer.
			return 1, fmt.Errorf("the model's answer was cut off (%s): it may write at most %d tokens at a time", stop, talkMaxTokens)
		}
		if stop != "tool_use" || len(calls) == 0 {
			return 0, nil
		}
		var results []map[string]any
		for _, c := range calls {
			text, isErr := t.call(ctx, tools, sessions, c)
			results = append(results, map[string]any{
				"type": "tool_result", "tool_use_id": c.ID, "content": text, "is_error": isErr,
			})
		}
		conv = append(conv, message{Role: "user", Content: results})
	}
	return 1, fmt.Errorf("the model asked for tools %d times without answering", talkMaxTurns)
}

// post sends a JSON body to the gateway as this session, with the edge's
// secret, and answers the response body.
func (t *talk) post(ctx context.Context, path string, body any, header map[string]string) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.gatewayURL, "/")+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", t.token)
	if t.edgeSecret != "" {
		req.Header.Set(gateway.EdgeSecretHeader, t.edgeSecret)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	return t.http.Do(req)
}

// ask asks the model once, with the conversation so far and the tools.
func (t *talk) ask(ctx context.Context, conv []message, tools []tool) ([]block, string, error) {
	body := map[string]any{"model": t.model, "max_tokens": talkMaxTokens, "messages": conv}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	resp, err := t.post(ctx, "/v1/messages", body, map[string]string{"anthropic-version": "2023-06-01"})
	if err != nil {
		return nil, "", fmt.Errorf("asking the model: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("the model answered %d: %s", resp.StatusCode, gateway.ErrorMessage(raw))
	}
	var a struct {
		Content    []block `json:"content"`
		StopReason string  `json:"stop_reason"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, "", fmt.Errorf("reading the model's answer: %w", err)
	}
	return a.Content, a.StopReason, nil
}

// rpc sends one MCP JSON-RPC message to a tool service through the gateway,
// with its MCP session if it gave one, and answers the result, reading a
// JSON answer or an event stream's first data.
func (t *talk) rpc(ctx context.Context, service, mcpSession string, msg map[string]any) (json.RawMessage, string, error) {
	h := map[string]string{"Accept": "application/json, text/event-stream"}
	if mcpSession != "" {
		h["Mcp-Session-Id"] = mcpSession
	}
	resp, err := t.post(ctx, "/tools/"+service+"/mcp", msg, h)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	sid := resp.Header.Get("Mcp-Session-Id")
	if sid == "" {
		sid = mcpSession
	}
	if _, isCall := msg["id"]; !isCall {
		return nil, sid, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		return nil, sid, fmt.Errorf("tool service %s answered %d: %s", service, resp.StatusCode, gateway.ErrorMessage(raw))
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(bytes.NewReader(raw))
		sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
				raw = []byte(strings.TrimSpace(d))
				break
			}
		}
	}
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, sid, fmt.Errorf("tool service %s: %w", service, err)
	}
	if r.Error != nil {
		return nil, sid, errors.New(r.Error.Message)
	}
	return r.Result, sid, nil
}

// listTools opens each tool service and lists its tools, named for the
// model: a name the Messages API takes, letters, digits, _ and - only.
func (t *talk) listTools(ctx context.Context) ([]tool, map[string]string, error) {
	sessions := map[string]string{}
	var tools []tool
	id := 0
	for _, svc := range t.tools {
		id++
		_, sid, err := t.rpc(ctx, svc.Name, "", map[string]any{
			"jsonrpc": "2.0", "id": id, "method": "initialize",
			"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
				"clientInfo": map[string]string{"name": "agent-workspace", "version": "talk"}},
		})
		if err != nil {
			return nil, nil, fmt.Errorf("opening tool service %s: %w", svc.Name, err)
		}
		sessions[svc.Name] = sid
		_, _, _ = t.rpc(ctx, svc.Name, sid, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
		id++
		res, _, err := t.rpc(ctx, svc.Name, sid, map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/list"})
		if err != nil {
			return nil, nil, fmt.Errorf("listing tool service %s's tools: %w", svc.Name, err)
		}
		var list struct {
			Tools []struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(res, &list); err != nil {
			return nil, nil, err
		}
		for _, x := range list.Tools {
			schema := x.InputSchema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, tool{
				Name: modelName(x.Name), Description: x.Description, InputSchema: schema,
				service: svc.Name, mcpName: x.Name,
			})
		}
	}
	return tools, sessions, nil
}

// modelName is a tool's name as the model may call it: a dot, such as in
// bluesky.post, becomes two underscores.
func modelName(name string) string {
	var b strings.Builder
	for _, r := range strings.ReplaceAll(name, ".", "__") {
		if r == '_' || r == '-' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	s := b.String()
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// call runs one tool the model asked for and answers its result as text,
// and whether it failed. A failure is the model's to read, not the end of
// the session.
func (t *talk) call(ctx context.Context, tools []tool, sessions map[string]string, c block) (string, bool) {
	var found *tool
	for i := range tools {
		if tools[i].Name == c.Name {
			found = &tools[i]
		}
	}
	if found == nil {
		return fmt.Sprintf("there is no tool %q", c.Name), true
	}
	args := json.RawMessage(c.Input)
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	res, _, err := t.rpc(ctx, found.service, sessions[found.service], map[string]any{
		"jsonrpc": "2.0", "id": c.ID, "method": "tools/call",
		"params": map[string]any{"name": found.mcpName, "arguments": args},
	})
	if err != nil {
		return err.Error(), true
	}
	var r struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if json.Unmarshal(res, &r) != nil {
		return string(res), false
	}
	var parts []string
	for _, p := range r.Content {
		if p.Type == "text" {
			parts = append(parts, p.Text)
		}
	}
	if len(parts) == 0 {
		return string(res), r.IsError
	}
	return strings.Join(parts, "\n"), r.IsError
}
