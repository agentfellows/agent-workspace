package main

// Kodelet's extension for a checked shell (RFC 0028): Kodelet starts it as
// kodelet-extension-aw and speaks JSON-RPC 2.0 with it over stdin and
// stdout, each message after a Content-Length header, as LSP does. It
// registers one tool, shell, which runs a command as runChecked does.
// Kodelet's own bash tool is turned off in the same session, so when this
// process is gone there is no shell at all.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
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

// kodeletShell serves Kodelet until it closes stdin. Each request is
// answered on its own goroutine, so a command held for a person does not
// hold up the others; $/cancelRequest stops the one it names.
func kodeletShell(ctx context.Context, s session, stdin io.Reader, stdout io.Writer) error {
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
			result, rerr := kodeletAnswer(reqCtx, s, m)
			send(rpcMessage{ID: m.ID, Result: result, Error: rerr})
		}()
	}
}

// kodeletAnswer answers one request from Kodelet.
func kodeletAnswer(ctx context.Context, s session, m rpcMessage) (any, *rpcError) {
	switch m.Method {
	case "extension.initialize":
		timeout := float64(kodeletToolTimeout)
		return map[string]any{
			"name":    "aw",
			"version": "1",
			"tools": []map[string]any{{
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
				"timeoutInSec": timeout,
			}},
			"commands":      []any{},
			"shortcuts":     []any{},
			"subscriptions": []any{},
		}, nil
	case "extension.tool.execute":
		var p struct {
			Name  string `json:"name"`
			Input struct {
				Command string  `json:"command"`
				Timeout float64 `json:"timeout"`
			} `json:"input"`
			Context struct {
				Cwd string `json:"cwd"`
			} `json:"context"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}
		}
		if p.Name != "shell" {
			return nil, &rpcError{Code: -32602, Message: "no tool " + strconv.Quote(p.Name)}
		}
		res := runChecked(ctx, s, runRequest{Command: p.Input.Command, Cwd: p.Context.Cwd, Timeout: p.Input.Timeout})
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
