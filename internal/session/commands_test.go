package session

import (
	"context"
	"encoding/json"
	"github.com/agentfellows/agent-workspace/internal/workspace"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/sandbox"
)

func TestCommandSettingsAreManagedAndReadOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "claude-code")
	if err := writeCommandSettings(manifest.Commands{Check: "desk"}, dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workspace.RemoveTree(dir) })
	raw, err := os.ReadFile(filepath.Join(dir, "managed-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		AllowManagedHooksOnly bool `json:"allowManagedHooksOnly"`
		DisableAllHooks       bool `json:"disableAllHooks"`
		Hooks                 map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if !s.AllowManagedHooksOnly || s.DisableAllHooks {
		t.Errorf("hooks from other sources are not kept out: %s", raw)
	}
	pre := s.Hooks["PreToolUse"]
	if len(pre) != 1 || pre[0].Matcher != "Bash" || pre[0].Hooks[0].Command != "aw-tool check-command desk" || pre[0].Hooks[0].Timeout != 660 {
		t.Errorf("PreToolUse %+v", pre)
	}
	for _, event := range []string{"PostToolUse", "PostToolUseFailure"} {
		if h := s.Hooks[event]; len(h) != 1 || h[0].Hooks[0].Command != "aw-tool command-ran desk" {
			t.Errorf("%s %+v", event, h)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "managed-settings.json"), []byte("{}"), 0o644); err == nil {
		t.Error("the settings could be changed")
	}
	if err := os.WriteFile(filepath.Join(dir, "other.json"), []byte("{}"), 0o644); err == nil {
		t.Error("a file could be added beside them")
	}
}

func TestCheckingCommandsNeedsAnIsolatingSandbox(t *testing.T) {
	up := fakeSetup(t, "#!/bin/sh\ncat > /dev/null\necho ran\n")
	home := t.TempDir()
	m := mustParse(t, "version: 1\nname: c\nduration: 1m\n"+
		"agent:\n  harnesses: [claude-code]\n  commands:\n    check: desk\n"+
		"tools:\n  services:\n    - {name: desk, url: 'http://127.0.0.1:9/tools'}\n")
	var out strings.Builder
	res, err := Run(context.Background(), Options{
		Manifest:    m,
		Home:        home,
		Sandbox:     sandbox.None{},
		GatewayAddr: "127.0.0.1:0",
		Upstream:    up,
		Prompt:      "list the files",
		Stdio:       sandbox.Stdio{Out: &out, Err: io.Discard},
	})
	if err == nil || !strings.Contains(err.Error(), "needs a sandbox that isolates the filesystem") {
		t.Fatalf("err %v, outcome %s", err, res.Outcome)
	}
	if strings.Contains(out.String(), "ran") {
		t.Error("the harness ran")
	}
	if _, err := os.Stat(CommandsDir(home, res.ID)); !os.IsNotExist(err) {
		t.Errorf("the settings were kept after the session: %v", err)
	}
}
