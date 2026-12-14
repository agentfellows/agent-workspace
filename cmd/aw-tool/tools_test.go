package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestHarnessToolName(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"desk", "posts.draft"}:          "desk_posts_draft",
		{"company", "greet"}:             "company_greet",
		{"a b", strings.Repeat("x", 80)}: "a_b_" + strings.Repeat("x", 60),
	} {
		if got := harnessToolName(in[0], in[1]); got != want {
			t.Errorf("%v: %q, want %q", in, got, want)
		}
	}
}

func TestKodeletAllowed(t *testing.T) {
	tools := []sessionTool{{name: "company_greet"}}
	for _, tc := range []struct {
		level   string
		checked bool
		want    []string
	}{
		{"", false, nil},
		{"none", false, []string{"skill", "company_greet"}},
		{"files", false, append(append([]string{}, kodeletFiles...), "company_greet")},
		{"shell", false, append(append(append([]string{}, kodeletFiles...), kodeletCommands...), "company_greet")},
		{"shell", true, append(append([]string{}, kodeletFiles...), "web_fetch", "shell", "company_greet")},
		{"", true, append(append([]string{}, kodeletFiles...), "web_fetch", "shell", "company_greet")},
	} {
		if got := kodeletAllowed(tc.level, tc.checked, tools); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q checked=%v: %q, want %q", tc.level, tc.checked, got, tc.want)
		}
	}
}

// kodelet-tools lists the session's tools from the service.
func TestKodeletTools(t *testing.T) {
	base, _ := service(t)
	t.Setenv("ANTHROPIC_BASE_URL", base)
	t.Setenv("ANTHROPIC_API_KEY", "aw-sess-test")
	t.Setenv("AW_TOOLS", "company")
	t.Setenv("AW_BUILTINS", "none")
	t.Setenv("AW_COMMANDS_CHECK", "")
	var out bytes.Buffer
	if code, err := run([]string{"kodelet-tools"}, nil, &out); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	var got []string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !reflect.DeepEqual(got, []string{"skill", "company_greet"}) {
		t.Errorf("%s %v", out.String(), err)
	}
}

// Kodelet's extension serves the session's tools by name, and no shell
// unless commands are checked.
func TestKodeletExtensionServesTools(t *testing.T) {
	base, seen := service(t)
	k := startKodelet(t, &kodeletSetup{base: base, token: "aw-sess-test", services: []string{"company"}})
	init := k.call("extension.initialize", map[string]any{})
	b, _ := json.Marshal(init.Result)
	var reg struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(b, &reg); err != nil || len(reg.Tools) != 1 || reg.Tools[0].Name != "company_greet" || reg.Tools[0].InputSchema["type"] != "object" {
		t.Fatalf("registration: %s", b)
	}
	call := func(input any) (string, string) {
		m := k.call("extension.tool.execute", map[string]any{"name": "company_greet", "input": input})
		r, _ := m.Result.(map[string]any)
		c, _ := r["content"].(string)
		e, _ := r["error"].(string)
		return c, e
	}
	if c, e := call(map[string]any{"name": "Ada"}); e != "" || !strings.Contains(c, "Hello, Ada") {
		t.Errorf("a call: %q %q", c, e)
	}
	if seen.Get("Authorization") != "Bearer aw-sess-test" {
		t.Errorf("the session token was not sent: %v", seen)
	}
	if _, e := call(map[string]any{}); !strings.Contains(e, "name") {
		t.Errorf("a tool's error: %q", e)
	}
	if m := k.call("extension.tool.execute", map[string]any{"name": "shell", "input": map[string]any{"command": "true"}}); m.Error == nil {
		t.Errorf("a shell was served with no check: %+v", m)
	}
}
