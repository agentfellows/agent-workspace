package main

// A shell that checks each command before it runs it (RFC 0028), for the
// harnesses whose own shell is turned off when commands are checked:
//
//	aw-tool run-command <service>       one command, as JSON on stdin
//	aw-tool kodelet-extension <service> Kodelet's extension (kodelet.go)
//
// OpenCode's plugin runs the first for each call of its shell tool.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// The time a command may run, unless it asks for less or more, and the most
// it may ask for.
const (
	defaultRunTimeout = 2 * time.Minute
	maxRunTimeout     = 10 * time.Minute
)

// The most of a command's output given back to the harness: its last part,
// where a failure usually shows.
const maxShellOutput = 64 << 10

// shellDescription is what the model reads about the shell tool.
const shellDescription = "Run a shell command with bash. Each command is checked before it runs: " +
	"it may be refused, with the reason, or held until a person decides. " +
	"The output is stdout and stderr together, at most its last 64 KB. " +
	"It runs in the workspace unless the command changes folder; nothing carries over between commands."

// runRequest is one command for the shell.
type runRequest struct {
	Command string `json:"command"`
	// Cwd is the folder it runs in: the workspace when empty.
	Cwd string `json:"cwd"`
	// Timeout is in seconds; 0 is the default.
	Timeout float64 `json:"timeout"`
}

// runResult is what the shell answers: whether the command ran, why not
// when it did not, what it printed and its exit status.
type runResult struct {
	Ran    bool   `json:"ran"`
	Reason string `json:"reason,omitempty"`
	Output string `json:"output"`
	Exit   int    `json:"exit"`
}

// session is what a checked shell needs to reach its service.
type session struct {
	base, token, service string
	// ok is false outside a session, or when the service is not one of
	// the session's: every command is then refused.
	ok     bool
	reason string
}

// runCommand reads one request from stdin, runs it as runChecked does, and
// prints the result. It exits 0 whatever happened: the result says.
func runCommand(ctx context.Context, s session, stdin io.Reader, out io.Writer) (int, error) {
	var req runRequest
	if err := json.NewDecoder(stdin).Decode(&req); err != nil {
		return 0, printJSON(out, runResult{Reason: "the command could not be read: " + err.Error(), Exit: -1})
	}
	return 0, printJSON(out, runChecked(ctx, s, req))
}

// runChecked asks the service about req, runs it only when the service
// answers run, and tells the service what it printed.
func runChecked(ctx context.Context, s session, req runRequest) runResult {
	refuse := func(reason string) runResult { return runResult{Reason: reason, Exit: -1} }
	switch {
	case !s.ok:
		return refuse(s.reason)
	case req.Command == "":
		return refuse("there is no command to run")
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = workspaceDir
	}
	if !filepath.IsAbs(cwd) {
		return refuse(fmt.Sprintf("the folder %q is not an absolute path", cwd))
	}
	checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	allow, reason := check(checkCtx, s.base, s.token, s.service, req.Command, cwd)
	cancel()
	if !allow {
		return refuse(reason)
	}
	output, exit := execute(ctx, req.Command, cwd, timeoutOf(req.Timeout))
	report(s.base, s.token, s.service, req.Command, cwd, output, exit != 0)
	return runResult{Ran: true, Output: output, Exit: exit}
}

// timeoutOf is the time a command asked for, within the limits.
func timeoutOf(seconds float64) time.Duration {
	if seconds <= 0 {
		return defaultRunTimeout
	}
	return min(time.Duration(seconds*float64(time.Second)), maxRunTimeout)
}

// execute runs command with bash in cwd and answers its output and exit
// status: -1 when it could not start, was stopped at its time limit, or
// when ctx ended first. Stopping it stops every process it started, as they
// share a process group.
func execute(ctx context.Context, command, cwd string, timeout time.Duration) (string, int) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A process the command left running keeps the output open; stop
	// waiting for it shortly after the command itself ends.
	cmd.WaitDelay = 5 * time.Second
	var out tail
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := out.String()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return text, 0
	case ctx.Err() != nil:
		return text + fmt.Sprintf("\n(stopped: it ran past its time limit of %s, or was cancelled)", timeout), -1
	case errors.As(err, &exitErr) && exitErr.ExitCode() >= 0:
		return text, exitErr.ExitCode()
	default:
		return text + "\n(" + err.Error() + ")", -1
	}
}

// tail keeps the last maxShellOutput bytes written to it.
type tail struct {
	buf []byte
	cut bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	// Trim only when well past the limit, so long output is not copied on
	// every write.
	if len(t.buf) > 2*maxShellOutput {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-maxShellOutput:]...)
		t.cut = true
	}
	return len(p), nil
}

func (t *tail) String() string {
	b := t.buf
	if len(b) > maxShellOutput {
		b, t.cut = b[len(b)-maxShellOutput:], true
	}
	if t.cut {
		return "(the output was longer; this is its last 64 KB)\n" + string(b)
	}
	return string(b)
}
