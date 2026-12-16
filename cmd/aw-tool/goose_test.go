package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// gooseExtensions decodes the extensions of a configuration gooseConfig wrote.
func gooseExtensions(t *testing.T, g gooseSetup) map[string]map[string]any {
	t.Helper()
	b, err := gooseConfig(g)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Provider   string                    `json:"GOOSE_PROVIDER"`
		Model      string                    `json:"GOOSE_MODEL"`
		Host       string                    `json:"ANTHROPIC_HOST"`
		Mode       string                    `json:"GOOSE_MODE"`
		Extensions map[string]map[string]any `json:"extensions"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Provider != "anthropic" || cfg.Model != g.model || cfg.Host != g.base || cfg.Mode != "auto" {
		t.Errorf("config: %s", b)
	}
	if strings.Contains(string(b), "secret-token") {
		t.Errorf("the configuration holds the token: %s", b)
	}
	return cfg.Extensions
}

// enabled lists the extensions a configuration turns on, and the tools
// each is narrowed to.
func enabled(ext map[string]map[string]any) map[string]string {
	out := map[string]string{}
	for name, e := range ext {
		if e["enabled"] != true {
			continue
		}
		var tools []string
		if list, ok := e["available_tools"].([]any); ok {
			for _, x := range list {
				tools = append(tools, x.(string))
			}
		}
		out[name] = strings.Join(tools, ",")
	}
	return out
}

// Each level turns on only what it allows, and every one of goose's own
// extensions is named, on or off, so none is on by default (RFC 0030).
func TestGooseConfigByLevel(t *testing.T) {
	base := gooseSetup{model: "m", base: "http://edge:8080", services: []string{"desk"}}
	cases := []struct {
		name     string
		builtins string
		check    string
		want     map[string]string
	}{
		{"none", "none", "", map[string]string{"desk": ""}},
		{"files", "files", "", map[string]string{"desk": "", "developer": "write,edit,tree", "workspace": ""}},
		{"shell", "shell", "", map[string]string{"desk": "", "developer": ""}},
		{"checked shell", "shell", "desk", map[string]string{"desk": "", "developer": "write,edit,tree", "workspace": ""}},
		{"checked, no level", "", "desk", map[string]string{"desk": "", "developer": "write,edit,tree", "workspace": ""}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := base
			g.builtins, g.check = c.builtins, c.check
			ext := gooseExtensions(t, g)
			got := enabled(ext)
			if len(got) != len(c.want) {
				t.Errorf("enabled %v, want %v", got, c.want)
			}
			for name, tools := range c.want {
				if got[name] != tools {
					t.Errorf("%s: tools %q, want %q (enabled %v)", name, got[name], tools, got)
				}
			}
			for _, own := range gooseOwnExtensions {
				if _, ok := ext[own]; !ok {
					t.Errorf("goose's own %s is not named, so goose would turn it on", own)
				}
			}
			args := ext["workspace"]["args"]
			if c.check != "" && !slices.Equal(toStrings(args), []string{"goose-extension", c.check}) {
				t.Errorf("the extension does not check with %s: %v", c.check, args)
			}
			if c.check == "" && args != nil && !slices.Equal(toStrings(args), []string{"goose-extension"}) {
				t.Errorf("the extension has a shell with no check: %v", args)
			}
		})
	}
}

func toStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		out = append(out, x.(string))
	}
	return out
}

// With no level and no check, goose keeps its defaults: only the session's
// services are written.
func TestGooseConfigDefaults(t *testing.T) {
	ext := gooseExtensions(t, gooseSetup{model: "m", base: "http://edge:8080", services: []string{"desk"}})
	if len(ext) != 1 {
		t.Errorf("extensions: %v", ext)
	}
	desk := ext["desk"]
	if desk["type"] != "streamable_http" || desk["uri"] != "http://edge:8080/tools/desk/mcp" {
		t.Errorf("desk: %v", desk)
	}
	headers, _ := desk["headers"].(map[string]any)
	if headers["Authorization"] != "Bearer $AW_SESSION_TOKEN" || !slices.Equal(toStrings(desk["env_keys"]), []string{"AW_SESSION_TOKEN"}) {
		t.Errorf("desk's token is not taken from the environment: %v", desk)
	}
}

// A tool service named workspace keeps its name; agent-workspace's own
// extension takes another.
func TestGooseExtensionNameAvoidsAService(t *testing.T) {
	ext := gooseExtensions(t, gooseSetup{model: "m", base: "http://edge:8080", services: []string{"workspace"}, builtins: "files"})
	if ext["workspace"]["type"] != "streamable_http" || ext["aw_workspace"]["type"] != "stdio" {
		t.Errorf("extensions: %v", ext)
	}
}

func TestGooseConfigNeedsAModel(t *testing.T) {
	t.Setenv("AW_MODEL", "")
	var out strings.Builder
	if code, err := writeGooseConfig("http://edge:8080", nil, &out); code == 0 || err == nil {
		t.Errorf("written with no model: %q", out.String())
	}
}

// read reads text under its roots, and nothing outside them, links
// included.
func TestReadFile(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "notes.txt"), "hello")
	write(filepath.Join(other, "secret.txt"), "no")
	if err := os.Symlink(filepath.Join(other, "secret.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(root, "big.txt"), strings.Repeat("a", maxRead+10))
	write(filepath.Join(root, "bin.dat"), "\xff\xfe\x00")
	roots := []string{root}

	if text, err := readFile(roots, "notes.txt"); err != nil || text != "hello" {
		t.Errorf("relative: %q, %v", text, err)
	}
	if text, err := readFile(roots, filepath.Join(root, "notes.txt")); err != nil || text != "hello" {
		t.Errorf("absolute: %q, %v", text, err)
	}
	for _, path := range []string{filepath.Join(other, "secret.txt"), "link.txt", "../" + filepath.Base(other) + "/secret.txt"} {
		if text, err := readFile(roots, path); err == nil {
			t.Errorf("%s was read from outside: %q", path, text)
		}
	}
	if text, err := readFile(roots, "big.txt"); err != nil || !strings.HasSuffix(text, "first 256 KB)") {
		t.Errorf("a long file: %v, ends %q", err, text[max(0, len(text)-40):])
	}
	if _, err := readFile(roots, "bin.dat"); err == nil {
		t.Error("a file that is not text was read")
	}
	if _, err := readFile(roots, "."); err == nil {
		t.Error("a folder was read")
	}
}

// The extension offers read, and shell only when commands are checked; a
// shell outside a session refuses every command.
func TestGooseExtensionTools(t *testing.T) {
	ctx := context.Background()
	list := func(shell *session) []string {
		t.Helper()
		s := mcp.NewServer(&mcp.Implementation{Name: "aw-tool", Version: "1"}, nil)
		addGooseTools(s, []string{t.TempDir()}, shell)
		st, ct := mcp.NewInMemoryTransports()
		if _, err := s.Connect(ctx, st, nil); err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Close()
		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range res.Tools {
			names = append(names, tool.Name)
		}
		if shell != nil {
			call, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shell", Arguments: map[string]any{"command": "echo hi"}})
			if err != nil {
				t.Fatal(err)
			}
			if !call.IsError || !strings.Contains(text(call), "not run: outside") {
				t.Errorf("an unchecked command was answered: %q", text(call))
			}
		}
		return names
	}
	if got := list(nil); !slices.Equal(got, []string{"read"}) {
		t.Errorf("tools with no check: %v", got)
	}
	outside := &session{ok: false, reason: "outside"}
	if got := list(outside); !slices.Equal(got, []string{"read", "shell"}) {
		t.Errorf("tools with a check: %v", got)
	}
}

// agent.subagents (RFC 0031): harness turns summon on at any level, with
// the level's extensions left as they are; off turns it off, at shell too.
func TestGooseSubagents(t *testing.T) {
	for _, c := range []struct {
		builtins, subagents string
		want                bool
	}{
		{"none", "harness", true},
		{"files", "harness", true},
		{"shell", "off", false},
		{"", "off", false},
	} {
		g := gooseSetup{model: "m", base: "http://edge:8080", services: []string{"desk"}, builtins: c.builtins, subagents: c.subagents}
		ext := gooseExtensions(t, g)
		if got := ext["summon"]["enabled"] == true; got != c.want {
			t.Errorf("%s/%s: summon enabled %v, want %v", c.builtins, c.subagents, got, c.want)
		}
		if c.builtins == "none" && ext["developer"]["enabled"] == true {
			t.Errorf("harness at none turned the developer extension on")
		}
	}
}
