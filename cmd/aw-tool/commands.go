package main

// Checking the harness's shell commands with a tool service (RFC 0027).
// Claude Code runs these two as hooks around its Bash tool:
//
//	aw-tool check-command <service>   before a command: may it run?
//	aw-tool command-ran <service>     after it: what it printed
//
// Each reads the hook's input as JSON on stdin.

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
	"time"
)

// The methods a service answers for commands; neither is a tool.
const (
	checkMethod = "agent-workspace/check_command"
	ranMethod   = "agent-workspace/command_ran"
)

// The most of a command's output sent to the service.
const maxOutput = 16 << 10

// How long a check may take: a service may hold a command for a person for
// up to 10 minutes. The hook's own limit in the settings is a minute more.
const checkTimeout = 10*time.Minute + 30*time.Second

// hookInput is the part of Claude Code's hook input read here.
type hookInput struct {
	Cwd       string `json:"cwd"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	// After the command: what Bash answered, or the error when it failed.
	ToolResponse json.RawMessage `json:"tool_response"`
	Error        string          `json:"error"`
	Event        string          `json:"hook_event_name"`
}

// checkCommand answers Claude Code's PreToolUse hook. It always prints a
// decision and exits 0: allow when the service answers run, deny with the
// reason otherwise, and deny when the service cannot be asked, so a command
// is never run unchecked.
func checkCommand(base, token, service string, stdin io.Reader, out io.Writer) (int, error) {
	decide := func(allow bool, reason string) (int, error) { return hookDecision(out, allow, reason) }
	var in hookInput
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		return decide(false, "the command could not be read to be checked: "+err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	var answer struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	params := map[string]any{"command": in.ToolInput.Command, "cwd": in.Cwd}
	if err := rpc(ctx, base, token, service, checkMethod, params, &answer); err != nil {
		return decide(false, "the command could not be checked, so it did not run: "+err.Error())
	}
	if answer.Decision == "run" {
		return decide(true, "")
	}
	reason := answer.Reason
	if reason == "" {
		reason = "the command was not allowed to run"
	}
	return decide(false, reason)
}

// hookDecision prints Claude Code's answer to a PreToolUse hook and exits
// 0, as Claude Code reads a decision only then.
func hookDecision(out io.Writer, allow bool, reason string) (int, error) {
	decision := "deny"
	if allow {
		decision = "allow"
	}
	return 0, printJSON(out, map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       decision,
			"permissionDecisionReason": reason,
		},
	})
}

// commandRan tells the service what a checked command printed. It never
// fails the hook: the command has already run.
func commandRan(base, token, service string, stdin io.Reader) (int, error) {
	var in hookInput
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		return 0, nil
	}
	output, failed := string(in.ToolResponse), false
	if in.Event == "PostToolUseFailure" {
		output, failed = in.Error, true
	}
	// A JSON string is sent as its text; an object as its JSON.
	var s string
	if json.Unmarshal([]byte(output), &s) == nil {
		output = s
	}
	if len(output) > maxOutput {
		output = output[:maxOutput]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	params := map[string]any{"command": in.ToolInput.Command, "cwd": in.Cwd, "output": output, "failed": failed}
	_ = rpc(ctx, base, token, service, ranMethod, params, nil)
	return 0, nil
}

// rpc sends one JSON-RPC request to the service through the gateway and
// reads its result into result, when given. It reads a plain JSON answer
// and one sent as a single server-sent event.
func rpc(ctx context.Context, base, token, service, method string, params any, result any) error {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/tools/"+service+"/mcp", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", service, resp.Status)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw = eventData(raw)
	}
	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return fmt.Errorf("%s answered something that is not JSON-RPC", service)
	}
	if reply.Error != nil {
		return refused{reply.Error.Message}
	}
	if result == nil {
		return nil
	}
	if len(reply.Result) == 0 {
		return errors.New(service + " answered no result")
	}
	return json.Unmarshal(reply.Result, result)
}

// eventData is the data of the first server-sent event in raw.
func eventData(raw []byte) []byte {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		if d, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
			return []byte(strings.TrimSpace(d))
		}
	}
	return raw
}
