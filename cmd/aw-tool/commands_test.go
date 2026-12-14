package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// checker is a tool service that checks commands (RFC 0027): `rm` waits for
// a person, anything else runs. It keeps each report of a command that ran.
func checker(t *testing.T) (base string, reports func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var got []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/tools/desk/mcp", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var result any
		switch req.Method {
		case checkMethod:
			command, _ := req.Params["command"].(string)
			if strings.HasPrefix(command, "rm ") {
				result = map[string]any{"decision": "wait", "reason": command + " waits for a person"}
			} else {
				result = map[string]any{"decision": "run"}
			}
		case ranMethod:
			mu.Lock()
			got = append(got, req.Params)
			mu.Unlock()
			result = map[string]any{}
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	})
	mux.HandleFunc("/tools/down/mcp", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts.URL, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), got...)
	}
}

// decision runs the PreToolUse hook and answers its decision and reason.
func decision(t *testing.T, args []string, stdin string) (string, string) {
	t.Helper()
	var out bytes.Buffer
	code, err := run(args, strings.NewReader(stdin), &out)
	if code != 0 || err != nil {
		t.Fatalf("exit %d, err %v: a hook always answers", code, err)
	}
	var answer struct {
		Hook struct {
			Event    string `json:"hookEventName"`
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil {
		t.Fatalf("not JSON: %s", out.String())
	}
	if answer.Hook.Event != "PreToolUse" {
		t.Errorf("event %q", answer.Hook.Event)
	}
	return answer.Hook.Decision, answer.Hook.Reason
}

func TestCheckCommand(t *testing.T) {
	base, _ := checker(t)
	t.Setenv("ANTHROPIC_BASE_URL", base)
	t.Setenv("ANTHROPIC_API_KEY", "aw-sess-test")
	t.Setenv("AW_TOOLS", "desk,down")
	input := func(command string) string {
		return `{"hook_event_name":"PreToolUse","cwd":"/workspace","tool_name":"Bash","tool_input":{"command":` +
			strings.TrimSpace(mustJSON(command)) + `}}`
	}
	cases := []struct {
		name, service, stdin, decision, reason string
	}{
		{"runs", "desk", input("ls /inputs"), "allow", ""},
		{"waits", "desk", input("rm -rf data"), "deny", "rm -rf data waits for a person"},
		{"service down", "down", input("ls"), "deny", "could not be checked"},
		{"not a service", "other", input("ls"), "deny", `no tool service "other"`},
		{"unreadable input", "desk", "not json", "deny", "could not be read"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, reason := decision(t, []string{"check-command", c.service}, c.stdin)
			if d != c.decision || !strings.Contains(reason, c.reason) {
				t.Errorf("%s %q, want %s %q", d, reason, c.decision, c.reason)
			}
		})
	}
}

func TestCheckCommandOutsideASession(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	d, reason := decision(t, []string{"check-command", "desk"}, `{}`)
	if d != "deny" || !strings.Contains(reason, "not an Agent Workspace session") {
		t.Errorf("%s %q", d, reason)
	}
}

func TestCommandRan(t *testing.T) {
	base, reports := checker(t)
	t.Setenv("ANTHROPIC_BASE_URL", base)
	t.Setenv("ANTHROPIC_API_KEY", "aw-sess-test")
	t.Setenv("AW_TOOLS", "desk")
	ran := `{"hook_event_name":"PostToolUse","cwd":"/workspace","tool_input":{"command":"ls"},` +
		`"tool_response":{"stdout":"a.txt\n","stderr":"ls: warning\n","interrupted":false}}`
	failed := `{"hook_event_name":"PostToolUseFailure","cwd":"/workspace","tool_input":{"command":"false"},` +
		`"error":"Exit code 1"}`
	for _, in := range []string{ran, failed, "not json"} {
		code, err := run([]string{"command-ran", "desk"}, strings.NewReader(in), &bytes.Buffer{})
		if code != 0 || err != nil {
			t.Fatalf("exit %d, err %v", code, err)
		}
	}
	got := reports()
	if len(got) != 2 {
		t.Fatalf("reports %v", got)
	}
	// What Claude Code's Bash printed, as text: stdout, then stderr.
	if got[0]["command"] != "ls" || got[0]["failed"] != false || got[0]["output"] != "a.txt\nls: warning\n" {
		t.Errorf("first %v", got[0])
	}
	if got[1]["command"] != "false" || got[1]["failed"] != true || got[1]["output"] != "Exit code 1" {
		t.Errorf("second %v", got[1])
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// The scripts sent with a check are the text files a command names in the
// workspace: nothing outside it, through a link or a path, and no binary or
// oversized file.
func TestScriptsOf(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	write := func(path string, b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "run.py"), []byte("print('sum')\n"))
	write(filepath.Join(root, "my notes.txt"), []byte("notes\n"))
	write(filepath.Join(root, "blob.bin"), []byte{0x7f, 'E', 'L', 'F', 0})
	write(filepath.Join(root, "big.txt"), bytes.Repeat([]byte("a"), maxScripts+1))
	write(filepath.Join(outside, "secret.txt"), []byte("not the workspace's\n"))
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link.py")); err != nil {
		t.Fatal(err)
	}
	command := `python3 run.py && cat "my notes.txt" ` + filepath.Join(outside, "secret.txt") +
		` link.py blob.bin big.txt run.py; ls missing.py`
	got := scriptsOf(command, root, root)
	var paths []string
	for _, s := range got {
		paths = append(paths, filepath.Base(s.Path))
	}
	if strings.Join(paths, ",") != "run.py,my notes.txt" {
		t.Fatalf("scripts %v", paths)
	}
	if got[0].Text != "print('sum')\n" {
		t.Errorf("text %q", got[0].Text)
	}
	if scriptsOf("python3 run.py", root, filepath.Join(root, "nowhere")) != nil {
		t.Error("a missing workspace gives no scripts")
	}
}

func TestWords(t *testing.T) {
	got := strings.Join(words(`python3 'a b.py'|tee "out.txt";echo x>y`), ",")
	if got != "python3,a b.py,tee,out.txt,echo,x,y" {
		t.Errorf("words %q", got)
	}
}
