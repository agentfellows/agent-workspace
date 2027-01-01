package main

// Checking the harness's shell commands with a tool service (RFC 0027).
// Claude Code runs these two as hooks around its Bash tool:
//
//	aw-tool check-command <service>   before a command: may it run?
//	aw-tool command-ran <service>     after it: what it printed
//
// Each reads the hook's input as JSON on stdin. The other
// harnesses are given a shell that checks each command itself (RFC 0028,
// shell.go).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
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

// The workspace: only files in it are sent as scripts.
const workspaceDir = "/workspace"

// The most of the scripts' text sent with a check, in all, and the most
// scripts: a judge reads at most this much (AgentFellows' RFC 0066).
const (
	maxScripts     = 64 << 10
	maxScriptFiles = 8
)

// script is a file a command names, sent for the service's judge.
type script struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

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
	return decide(check(ctx, base, token, service, in.ToolInput.Command, in.Cwd))
}

// check asks the service whether command may run in cwd, with the scripts
// it names. It answers false with the reason when the service refuses, and
// when the service cannot be asked: a command never runs unchecked.
func check(ctx context.Context, base, token, service, command, cwd string) (bool, string) {
	var answer struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	params := map[string]any{"command": command, "cwd": cwd}
	if scripts := scriptsOf(command, cwd, workspaceDir); len(scripts) > 0 {
		params["scripts"] = scripts
	}
	if err := rpc(ctx, base, token, service, checkMethod, params, &answer); err != nil {
		return false, "the command could not be checked, so it did not run: " + err.Error()
	}
	if answer.Decision == "run" {
		return true, ""
	}
	if answer.Reason == "" {
		return false, "the command was not allowed to run"
	}
	return false, answer.Reason
}

// scriptsOf reads the files in root that command names, such as run.py in
// `python3 run.py`, so a service's judge can read what the command would
// run. A word names a file when, taken from cwd, it is a regular text file
// in root, after following links: nothing outside the workspace is read.
// It reads at most maxScriptFiles files and maxScripts bytes in all; a
// file past the limit is left out, and the judge is told it saw none.
func scriptsOf(command, cwd, root string) []script {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil
	}
	var out []script
	seen := map[string]bool{}
	left := maxScripts
	for _, word := range words(command) {
		if len(out) == maxScriptFiles {
			break
		}
		path := word
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil || seen[real] || !strings.HasPrefix(real, root+string(filepath.Separator)) {
			continue
		}
		info, err := os.Stat(real)
		if err != nil || !info.Mode().IsRegular() || info.Size() > int64(left) {
			continue
		}
		b, err := os.ReadFile(real)
		// A file with a NUL byte is not text a judge can read.
		if err != nil || bytes.IndexByte(b, 0) >= 0 || len(b) > left {
			continue
		}
		seen[real] = true
		left -= len(b)
		out = append(out, script{Path: filepath.Clean(path), Text: string(b)})
	}
	return out
}

// words splits a command line into its words as a shell would, roughly:
// at spaces and the operators between commands, with quotes taken off. It
// only finds file names to read; it decides nothing.
func words(command string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range command {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote = r
		case strings.ContainsRune(" \t\n;&|()<>", r):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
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
	// A JSON string is sent as its text. Claude Code's Bash answers an
	// object with what the command printed in stdout and stderr: their
	// text, stderr after stdout. Any other object is sent as its JSON.
	var s string
	var printed struct {
		Stdout *string `json:"stdout"`
		Stderr string  `json:"stderr"`
	}
	switch {
	case json.Unmarshal([]byte(output), &s) == nil:
		output = s
	case json.Unmarshal([]byte(output), &printed) == nil && printed.Stdout != nil:
		output = *printed.Stdout
		if printed.Stderr != "" {
			if output != "" && !strings.HasSuffix(output, "\n") {
				output += "\n"
			}
			output += printed.Stderr
		}
	}
	report(base, token, service, in.ToolInput.Command, in.Cwd, output, failed)
	return 0, nil
}

// report tells the service what a checked command printed, at most
// maxOutput bytes of it. A report that fails is dropped: the command ran.
func report(base, token, service, command, cwd, output string, failed bool) {
	if len(output) > maxOutput {
		output = output[:maxOutput]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	params := map[string]any{"command": command, "cwd": cwd, "output": output, "failed": failed}
	_ = rpc(ctx, base, token, service, ranMethod, params, nil)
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
