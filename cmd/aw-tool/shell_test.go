package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runOne runs `aw-tool run-command <service>` with req and answers its result.
func runOne(t *testing.T, service string, req runRequest) runResult {
	t.Helper()
	b, _ := json.Marshal(req)
	var out bytes.Buffer
	code, err := run([]string{"run-command", service}, bytes.NewReader(b), &out)
	if code != 0 || err != nil {
		t.Fatalf("exit %d, err %v: the shell always answers", code, err)
	}
	var res runResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("not JSON: %s", out.String())
	}
	return res
}

func TestRunCommand(t *testing.T) {
	base, reports := checker(t)
	t.Setenv("ANTHROPIC_BASE_URL", base)
	t.Setenv("ANTHROPIC_API_KEY", "aw-sess-test")
	t.Setenv("AW_TOOLS", "desk,down")
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := runOne(t, "desk", runRequest{Command: "echo hello; echo oops >&2; ls", Cwd: dir})
	if !res.Ran || res.Exit != 0 || !strings.Contains(res.Output, "hello") || !strings.Contains(res.Output, "oops") || !strings.Contains(res.Output, "keep.txt") {
		t.Fatalf("an allowed command: %+v", res)
	}
	if got := reports(); len(got) != 1 || got[0]["command"] != "echo hello; echo oops >&2; ls" || got[0]["failed"] != false {
		t.Fatalf("its report: %v", got)
	}

	res = runOne(t, "desk", runRequest{Command: "exit 3", Cwd: dir})
	if !res.Ran || res.Exit != 3 {
		t.Fatalf("a failing command: %+v", res)
	}
	if got := reports(); len(got) != 2 || got[1]["failed"] != true {
		t.Fatalf("a failure is reported as one: %v", got)
	}

	// Refused by the service: it never runs, and nothing is reported.
	res = runOne(t, "desk", runRequest{Command: "rm " + keep, Cwd: dir})
	if res.Ran || !strings.Contains(res.Reason, "waits for a person") {
		t.Fatalf("a refused command: %+v", res)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("a refused command ran")
	}
	if len(reports()) != 2 {
		t.Fatal("a refused command was reported")
	}

	for name, svc := range map[string]string{"service down": "down", "service not in the session": "other"} {
		if res := runOne(t, svc, runRequest{Command: "touch " + filepath.Join(dir, name), Cwd: dir}); res.Ran {
			t.Fatalf("%s: %+v", name, res)
		}
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Fatalf("%s: the command ran", name)
		}
	}
	if res := runOne(t, "desk", runRequest{Command: "ls", Cwd: "relative"}); res.Ran {
		t.Fatalf("a relative folder: %+v", res)
	}
}

func TestRunCommandOutsideASession(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	if res := runOne(t, "desk", runRequest{Command: "true"}); res.Ran || !strings.Contains(res.Reason, "not an Agent Workspace session") {
		t.Fatalf("%+v", res)
	}
}

func TestExecuteStopsAtItsTimeLimit(t *testing.T) {
	start := time.Now()
	out, exit := execute(context.Background(), "echo started; sleep 30 & sleep 30", t.TempDir(), 300*time.Millisecond)
	if exit != -1 || !strings.Contains(out, "started") || !strings.Contains(out, "time limit") {
		t.Fatalf("exit %d, output %q", exit, out)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("it waited for the command, or for the process it left running")
	}
}

func TestTailKeepsTheEnd(t *testing.T) {
	var tl tail
	for i := range 3 * maxShellOutput / 10 {
		fmt.Fprintf(&tl, "%09d\n", i)
	}
	s := tl.String()
	if !strings.HasPrefix(s, "(the output was longer") || !strings.HasSuffix(s, fmt.Sprintf("%09d\n", 3*maxShellOutput/10-1)) {
		t.Fatalf("starts %q, ends %q", s[:60], s[len(s)-20:])
	}
	if len(s) > maxShellOutput+100 {
		t.Fatalf("%d bytes", len(s))
	}
	var short tail
	short.Write([]byte("ok"))
	if short.String() != "ok" {
		t.Fatal(short.String())
	}
}
