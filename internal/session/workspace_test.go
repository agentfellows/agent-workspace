package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/ledger"
	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
	"github.com/agentfellows/agent-workspace/internal/workspace"
)

// A harness that leaves a note on its first run and reads it back on later ones.
const noteHarness = `#!/bin/sh
cat >/dev/null
if [ -f note.txt ]; then echo "found: $(cat note.txt)"; else echo "from the first session" > note.txt; echo "wrote the note"; fi
`

func runNamed(t *testing.T, home string, doc string) (Result, string) {
	t.Helper()
	var out strings.Builder
	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, doc),
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    fakeSetup(t, noteHarness),
		UpstreamKey: "sk-owner",
		Prompt:      "go",
		Stdio:       sandbox.Stdio{Out: &out, Err: io.Discard},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, out.String()
}

func TestNamedWorkspaceKeepsFilesBetweenSessions(t *testing.T) {
	home := t.TempDir()
	const doc = "version: 1\nname: memory\nduration: 1m\nagent: {harnesses: [claude-code]}\nworkspace: {name: writer-1}\n"

	first, out1 := runNamed(t, home, doc)
	second, out2 := runNamed(t, home, doc)
	if out1 != "wrote the note\n" || out2 != "found: from the first session\n" {
		t.Fatalf("first session printed %q, second %q", out1, out2)
	}

	var a1, a2 WorkspaceAttached
	events(t, home, first.ID)[ledger.WorkspaceAttached].Decode(&a1)
	events(t, home, second.ID)[ledger.WorkspaceAttached].Decode(&a2)
	if a1 != (WorkspaceAttached{Name: "writer-1", Created: true}) || a2 != (WorkspaceAttached{Name: "writer-1", PriorSessions: 1}) {
		t.Errorf("workspace.attached: first %+v, second %+v", a1, a2)
	}
	if _, ok := events(t, home, second.ID)[ledger.WorkspaceReleased]; !ok {
		t.Error("missing workspace.released")
	}
	var created Created
	events(t, home, second.ID)[ledger.SessionCreated].Decode(&created)
	if created.Workspace != "writer-1" {
		t.Errorf("session.created workspace %q", created.Workspace)
	}
	// The files live in the store, not in either session's directory.
	if _, err := os.Stat(filepath.Join(WorkspacesDir(home), "writer-1", "files", "note.txt")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(Dir(home, second.ID), "workspace")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a named session should not also get a private workspace directory")
	}
}

func TestUnnamedWorkspaceStaysPrivateToItsSession(t *testing.T) {
	home := t.TempDir()
	const doc = "version: 1\nname: fresh\nduration: 1m\nagent: {harnesses: [claude-code]}\n"
	_, out1 := runNamed(t, home, doc)
	_, out2 := runNamed(t, home, doc)
	if out1 != "wrote the note\n" || out2 != "wrote the note\n" {
		t.Errorf("unnamed sessions shared files: %q then %q", out1, out2)
	}
}

func TestDifferentNamesDoNotShare(t *testing.T) {
	home := t.TempDir()
	_, _ = runNamed(t, home, "version: 1\nname: a\nduration: 1m\nagent: {harnesses: [claude-code]}\nworkspace: {name: agent-a}\n")
	_, out := runNamed(t, home, "version: 1\nname: b\nduration: 1m\nagent: {harnesses: [claude-code]}\nworkspace: {name: agent-b}\n")
	if out != "wrote the note\n" {
		t.Errorf("agent-b saw agent-a's note: %q", out)
	}
}

func TestBusyWorkspaceRefusesASecondSession(t *testing.T) {
	home := t.TempDir()
	store := workspace.Local{Root: WorkspacesDir(home)}
	held, err := store.Acquire(context.Background(), workspace.Request{Name: "writer-1", SessionID: "OTHER"})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	res, err := Run(context.Background(), Options{
		Manifest:    mustParse(t, "version: 1\nname: busy\nduration: 1m\nagent: {harnesses: [claude-code]}\nworkspace: {name: writer-1}\n"),
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    fakeSetup(t, noteHarness),
		UpstreamKey: "sk-owner",
		Prompt:      "go",
		Stdio:       sandbox.Stdio{Out: io.Discard, Err: io.Discard},
	})
	if !errors.Is(err, workspace.ErrBusy) {
		t.Fatalf("err %v, want ErrBusy", err)
	}
	seen := events(t, home, res.ID)
	if _, ran := seen[ledger.HarnessStarted]; ran {
		t.Error("the harness must not start")
	}
	var ended Ended
	seen[ledger.SessionEnded].Decode(&ended)
	if ended.Outcome != OutcomeError || !strings.Contains(ended.Error, "OTHER") {
		t.Errorf("session.ended %+v", ended)
	}
}

// The manifest repeats the workspace name rule so validation catches it early.
func TestManifestAndStoreAgreeOnNames(t *testing.T) {
	for _, name := range []string{"a", "writer-1", "team.docs_v2", strings.Repeat("x", 63), strings.Repeat("x", 64),
		"../x", "a/b", "a..b", "UPPER", "-lead", ".hidden", "white space", "/abs"} {
		_, merr := manifest.Parse([]byte("version: 1\nname: n\nduration: 1m\nagent: {harnesses: [claude-code]}\nworkspace: {name: \"" + name + "\"}\n"))
		serr := workspace.ValidName(name)
		if (merr == nil) != (serr == nil) {
			t.Errorf("name %q: manifest says %v, store says %v", name, merr, serr)
		}
	}
}
