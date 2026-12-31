package session

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/manifest"
)

// Each level is turned into the harness's own switches (RFC 0029).
func TestBuiltinsForClaudeCode(t *testing.T) {
	strict := []string{"--strict-mcp-config", "--setting-sources", ""}
	for level, want := range map[string][]string{
		"":                     {"claude", "--settings", claudeSettings},
		manifest.BuiltinsShell: append([]string{"claude", "--settings", claudeSettings}, strict...),
		manifest.BuiltinsFiles: append(append([]string{"claude", "--settings", claudeSettings}, strict...), "--tools", "Read,Write,Edit,Glob,Grep,NotebookEdit,TodoWrite,Skill"),
		manifest.BuiltinsNone:  append(append([]string{"claude", "--settings", claudeSettings}, strict...), "--tools", "Skill"),
	} {
		got, applied, err := harnessCommand("claude-code", false, "", manifest.Agent{Builtins: level})
		if err != nil || !applied || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q applied=%v %v, want %q", level, got, applied, err, want)
		}
	}
}

func TestBuiltinsForOpenCode(t *testing.T) {
	permission := func(a manifest.Agent) map[string]any {
		env := harnessEnv("opencode", "", a)
		var cfg map[string]any
		if err := json.Unmarshal([]byte(env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
			t.Fatal(err)
		}
		p, _ := cfg["permission"].(map[string]any)
		return p
	}
	if p := permission(manifest.Agent{Model: "m"}); p != nil {
		t.Errorf("no level denied %v", p)
	}
	if p := permission(manifest.Agent{Model: "m", Builtins: manifest.BuiltinsShell}); p != nil {
		t.Errorf("shell denied %v", p)
	}
	files := permission(manifest.Agent{Model: "m", Builtins: manifest.BuiltinsFiles})
	if files["bash"] != "deny" || files["webfetch"] != "deny" || files["read"] != nil || files["edit"] != nil {
		t.Errorf("files: %v", files)
	}
	none := permission(manifest.Agent{Model: "m", Builtins: manifest.BuiltinsNone})
	for _, tool := range []string{"read", "edit", "bash", "glob", "grep", "list", "task"} {
		if none[tool] != "deny" {
			t.Errorf("none left %s: %v", tool, none)
		}
	}
	checked := permission(manifest.Agent{Model: "m", Builtins: manifest.BuiltinsShell, Commands: manifest.Commands{Check: "desk"}})
	if checked["bash"] != "deny" || len(checked) != 1 {
		t.Errorf("checked: %v", checked)
	}
	env := harnessEnv("opencode", "", manifest.Agent{Model: "m", Builtins: manifest.BuiltinsFiles})
	if env["OPENCODE_DISABLE_PROJECT_CONFIG"] != "1" {
		t.Error("a level left the workspace's OpenCode settings on")
	}
}

func TestBuiltinsForKodelet(t *testing.T) {
	env := harnessEnv("kodelet", "", manifest.Agent{Model: "m", Builtins: manifest.BuiltinsFiles})
	if env["AW_BUILTINS"] != manifest.BuiltinsFiles {
		t.Errorf("env %v", env)
	}
	if env := harnessEnv("kodelet", "", manifest.Agent{Model: "m"}); slices.Contains(keys(env), "AW_BUILTINS") {
		t.Errorf("no level set AW_BUILTINS: %v", env)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// agent.subagents (RFC 0031): off takes Claude Code's subagent tools away
// at every level, harness gives Agent at the levels that list their tools.
func TestSubagentsForClaudeCode(t *testing.T) {
	for _, c := range []struct {
		a    manifest.Agent
		want string
	}{
		{manifest.Agent{Subagents: manifest.SubagentsOff}, "--disallowedTools Agent,Task,Workflow"},
		{manifest.Agent{Builtins: manifest.BuiltinsShell, Subagents: manifest.SubagentsOff}, "--disallowedTools Agent,Task,Workflow"},
		{manifest.Agent{Builtins: manifest.BuiltinsNone, Subagents: manifest.SubagentsHarness}, "--tools Skill,Agent"},
		{manifest.Agent{Builtins: manifest.BuiltinsFiles, Subagents: manifest.SubagentsHarness}, "--tools Read,Write,Edit,Glob,Grep,NotebookEdit,TodoWrite,Skill,Agent"},
	} {
		got, _, err := harnessCommand("claude-code", false, "", c.a)
		if err != nil || !strings.Contains(strings.Join(got, " "), c.want) {
			t.Errorf("%+v: %q %v, want %q in it", c.a, got, err, c.want)
		}
	}
	got, _, _ := harnessCommand("claude-code", false, "", manifest.Agent{Builtins: manifest.BuiltinsShell, Subagents: manifest.SubagentsHarness})
	if slices.Contains(got, "--disallowedTools") || slices.Contains(got, "--tools") {
		t.Errorf("harness at shell: %q", got)
	}
}

func TestSubagentsForOpenCode(t *testing.T) {
	permission := func(a manifest.Agent) map[string]any {
		var cfg map[string]any
		if err := json.Unmarshal([]byte(harnessEnv("opencode", "", a)["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
			t.Fatal(err)
		}
		p, _ := cfg["permission"].(map[string]any)
		return p
	}
	for _, level := range []string{"", manifest.BuiltinsNone, manifest.BuiltinsFiles, manifest.BuiltinsShell} {
		if p := permission(manifest.Agent{Model: "m", Builtins: level, Subagents: manifest.SubagentsOff}); p["task"] != "deny" {
			t.Errorf("off at %q left task: %v", level, p)
		}
		if p := permission(manifest.Agent{Model: "m", Builtins: level, Subagents: manifest.SubagentsHarness}); p["task"] != nil {
			t.Errorf("harness at %q denied task: %v", level, p)
		}
	}
	if p := permission(manifest.Agent{Model: "m", Builtins: manifest.BuiltinsNone, Subagents: manifest.SubagentsHarness}); p["bash"] != "deny" {
		t.Errorf("harness at none gave more than task: %v", p)
	}
}
