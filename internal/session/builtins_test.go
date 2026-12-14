package session

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/manifest"
)

// Each level is turned into the harness's own switches (RFC 0029).
func TestBuiltinsForClaudeCode(t *testing.T) {
	strict := []string{"--strict-mcp-config", "--setting-sources", ""}
	for level, want := range map[string][]string{
		"":                     {"claude"},
		manifest.BuiltinsShell: append([]string{"claude"}, strict...),
		manifest.BuiltinsFiles: append(append([]string{"claude"}, strict...), "--tools", "Read,Write,Edit,Glob,Grep,NotebookEdit,TodoWrite,Skill"),
		manifest.BuiltinsNone:  append(append([]string{"claude"}, strict...), "--tools", "Skill"),
	} {
		got, applied, err := harnessCommand("claude-code", false, "", manifest.Agent{Builtins: level})
		if err != nil || !applied || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q applied=%v %v, want %q", level, got, applied, err, want)
		}
	}
}

func TestBuiltinsForOpenCode(t *testing.T) {
	permission := func(a manifest.Agent) map[string]any {
		env := harnessEnv("opencode", a)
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
	env := harnessEnv("opencode", manifest.Agent{Model: "m", Builtins: manifest.BuiltinsFiles})
	if env["OPENCODE_DISABLE_PROJECT_CONFIG"] != "1" {
		t.Error("a level left the workspace's OpenCode settings on")
	}
}

func TestBuiltinsForKodelet(t *testing.T) {
	env := harnessEnv("kodelet", manifest.Agent{Model: "m", Builtins: manifest.BuiltinsFiles})
	if env["AW_BUILTINS"] != manifest.BuiltinsFiles {
		t.Errorf("env %v", env)
	}
	if env := harnessEnv("kodelet", manifest.Agent{Model: "m"}); slices.Contains(keys(env), "AW_BUILTINS") {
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
