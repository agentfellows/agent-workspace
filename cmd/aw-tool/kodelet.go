package main

// Kodelet's extension (RFC 0028, RFC 0029): Kodelet starts it as
// kodelet-extension-aw and speaks JSON-RPC 2.0 with it over stdin and
// stdout, each message after a Content-Length header, as LSP does. It
// registers the session's tools, each service's as <service>_<tool>, called
// through the gateway as aw-tool calls them; and, when commands are
// checked, the tool shell, which runs a command as runChecked does.
// Kodelet's own bash tool is turned off in such a session, so when this
// process is gone there is no shell at all.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The longest a shell call may take before Kodelet gives up on it, in
// seconds: a command may wait 10 minutes for a person, then run.
const kodeletToolTimeout = 21 * 60

// rpcMessage is a JSON-RPC request, notification or response.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// kodeletSetup is what the extension serves: the session's tool services
// and, when commands are checked, the checked shell.
type kodeletSetup struct {
	base, token string
	services    []string
	shell       *session
	// tools maps each registered name to its service and the tool's own
	// name, filled in when Kodelet asks for them.
	tools map[string][2]string
}

// kodeletShell serves Kodelet until it closes stdin. Each request is
// answered on its own goroutine, so a command held for a person does not
// hold up the others; $/cancelRequest stops the one it names.
func kodeletShell(ctx context.Context, k *kodeletSetup, stdin io.Reader, stdout io.Writer) error {
	r := bufio.NewReader(stdin)
	var mu sync.Mutex // one message written at a time
	send := func(m rpcMessage) {
		m.JSONRPC = "2.0"
		b, err := json.Marshal(m)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(stdout, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	var running sync.Map // request id -> its cancel func
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		payload, err := readFrame(r)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var m rpcMessage
		if err := json.Unmarshal(payload, &m); err != nil {
			continue
		}
		if m.Method == "$/cancelRequest" {
			var p struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal(m.Params, &p) == nil {
				if cancel, ok := running.Load(string(p.ID)); ok {
					cancel.(context.CancelFunc)()
				}
			}
			continue
		}
		// A notification or a response needs no answer.
		if len(m.ID) == 0 || m.Method == "" {
			continue
		}
		reqCtx, cancel := context.WithCancel(ctx)
		running.Store(string(m.ID), cancel)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer cancel()
			defer running.Delete(string(m.ID))
			result, rerr := kodeletAnswer(reqCtx, k, m)
			send(rpcMessage{ID: m.ID, Result: result, Error: rerr})
		}()
	}
}

// kodeletAnswer answers one request from Kodelet.
func kodeletAnswer(ctx context.Context, k *kodeletSetup, m rpcMessage) (any, *rpcError) {
	switch m.Method {
	case "extension.initialize":
		tools := []map[string]any{}
		if k.shell != nil {
			tools = append(tools, map[string]any{
				"name":        "shell",
				"description": shellDescription,
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command": map[string]any{"type": "string", "description": "The command to run"},
						"timeout": map[string]any{"type": "integer", "description": "Seconds it may run: 120 unless given, at most 600"},
					},
					"required": []string{"command"},
				},
				"timeoutInSec": float64(kodeletToolTimeout),
			})
		}
		listed, err := sessionTools(ctx, k.base, k.token, k.services)
		if err != nil {
			// Kodelet starts without the tools rather than not at all; the
			// model reads that none is offered.
			fmt.Fprintf(os.Stderr, "aw-tool: listing the session's tools: %v\n", err)
		}
		k.tools = map[string][2]string{}
		for _, t := range listed {
			k.tools[t.name] = [2]string{t.service, t.tool.Name}
			schema := t.tool.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object"}
			}
			tools = append(tools, map[string]any{
				"name":         t.name,
				"description":  t.tool.Description,
				"inputSchema":  schema,
				"timeoutInSec": float64(callTimeout / time.Second),
			})
		}
		return map[string]any{
			"name":          "aw",
			"version":       "1",
			"tools":         tools,
			"commands":      []any{},
			"shortcuts":     []any{},
			"subscriptions": []any{},
		}, nil
	case "extension.tool.execute":
		var p struct {
			Name    string          `json:"name"`
			Input   json.RawMessage `json:"input"`
			Context struct {
				Cwd string `json:"cwd"`
			} `json:"context"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}
		}
		if target, ok := k.tools[p.Name]; ok {
			return kodeletCall(ctx, k, target[0], target[1], p.Input), nil
		}
		if p.Name != "shell" || k.shell == nil {
			return nil, &rpcError{Code: -32602, Message: "no tool " + strconv.Quote(p.Name)}
		}
		var in struct {
			Command string  `json:"command"`
			Timeout float64 `json:"timeout"`
		}
		if err := json.Unmarshal(p.Input, &in); err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid input: " + err.Error()}
		}
		res := runChecked(ctx, *k.shell, runRequest{Command: in.Command, Cwd: p.Context.Cwd, Timeout: in.Timeout})
		switch {
		case !res.Ran:
			return map[string]any{"content": "", "error": "The command did not run: " + res.Reason}, nil
		case res.Exit != 0:
			return map[string]any{"content": res.Output, "error": fmt.Sprintf("The command failed with exit status %d.", res.Exit)}, nil
		default:
			return map[string]any{"content": res.Output}, nil
		}
	case "extension.event.handle":
		// Nothing is subscribed; an event sent anyway changes nothing.
		return map[string]any{}, nil
	}
	return nil, &rpcError{Code: -32601, Message: "unknown method " + m.Method}
}

// kodeletCall calls a session tool for Kodelet and answers its result: the
// tool's text, or its error.
func kodeletCall(ctx context.Context, k *kodeletSetup, service, tool string, input json.RawMessage) map[string]any {
	var arguments map[string]any
	if len(input) > 0 && string(input) != "null" {
		if err := json.Unmarshal(input, &arguments); err != nil {
			return map[string]any{"content": "", "error": "the arguments are not a JSON object: " + err.Error()}
		}
	}
	text, err := callTool(ctx, k.base, k.token, service, tool, arguments)
	if err != nil {
		return map[string]any{"content": "", "error": err.Error()}
	}
	return map[string]any{"content": text}
}

// readFrame reads one message: headers, a blank line, then Content-Length
// bytes. It answers io.EOF when the stream ends between messages.
func readFrame(r *bufio.Reader) ([]byte, error) {
	header, err := textproto.NewReader(r).ReadMIMEHeader()
	if err != nil {
		if errors.Is(err, io.EOF) && len(header) == 0 {
			return nil, io.EOF
		}
		return nil, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(header.Get("Content-Length")))
	if err != nil || n < 0 || n > 64<<20 {
		return nil, fmt.Errorf("a message without a valid Content-Length")
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}
