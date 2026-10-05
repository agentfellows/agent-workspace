package manifest

import (
	"strings"
	"testing"
	"time"
)

func TestParseValidAppliesDefaults(t *testing.T) {
	m, err := Parse([]byte(`
version: 1
name: demo
duration: 75m
budget:
  tokens: 250000
  cost_usd: 5
`))
	if err != nil {
		t.Fatal(err)
	}
	if m.Duration.Duration != 75*time.Minute {
		t.Errorf("duration = %v", m.Duration)
	}
	if got := m.Agent.Harnesses; len(got) != 1 || got[0] != "claude-code" {
		t.Errorf("harnesses default = %v", got)
	}
	if m.Network.Egress != "deny" {
		t.Errorf("egress default = %q", m.Network.Egress)
	}
	if !*m.Observers.Record {
		t.Error("record should default to true")
	}
}

func TestParseReportsAllErrors(t *testing.T) {
	_, err := Parse([]byte(`
version: 2
duration: 0s
agent:
  harnesses: [vim]
budget:
  cost_usd: -1
network:
  egress: sometimes
`))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"version", "name", "duration", "unknown harness", "cost_usd", "egress"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q:\n%v", want, err)
		}
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	_, err := Parse([]byte("version: 1\nname: x\nduration: 1m\nbudgte: {}\n"))
	if err == nil || !strings.Contains(err.Error(), "budgte") {
		t.Fatalf("expected unknown field error, got %v", err)
	}
}

func TestPermissionsDefaultAndValidation(t *testing.T) {
	m, err := Parse([]byte("version: 1\nname: p\nduration: 1m\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Agent.Permissions.Mode != PermissionsDefault || m.Agent.Permissions.IsSet() {
		t.Errorf("default permissions %+v", m.Agent.Permissions)
	}

	m, err = Parse([]byte("version: 1\nname: p\nduration: 1m\nagent:\n  permissions:\n    mode: full\n    allow: [Read, \"Bash(git *)\"]\n    deny: [\"Bash(curl *)\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p := m.Agent.Permissions; p.Mode != PermissionsFull || len(p.Allow) != 2 || len(p.Deny) != 1 || !p.IsSet() {
		t.Errorf("parsed permissions %+v", p)
	}

	_, err = Parse([]byte("version: 1\nname: p\nduration: 1m\nagent:\n  permissions:\n    mode: yolo\n    allow: [\"Read,Write\"]\n    deny: [\"\"]\n"))
	if err == nil {
		t.Fatal("want validation errors")
	}
	for _, want := range []string{"agent.permissions.mode", "agent.permissions.allow", "agent.permissions.deny"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}

func TestParseAllowRule(t *testing.T) {
	good := map[string]AllowRule{
		"registry.npmjs.org":      {Host: "registry.npmjs.org"},
		"Registry.NPMJS.org":      {Host: "registry.npmjs.org"},
		"*.githubusercontent.com": {Host: "githubusercontent.com", Wildcard: true},
		"github.com:22":           {Host: "github.com", Port: 22},
		"*.example.co.uk:8443":    {Host: "example.co.uk", Wildcard: true, Port: 8443},
		" api.deepseek.com ":      {Host: "api.deepseek.com"},
	}
	for in, want := range good {
		got, err := ParseAllowRule(in)
		if err != nil || got != want {
			t.Errorf("%q: got %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "*", "*.com.*", "a.*.com", "10.0.0.1", "10.0.0.0/8", "[::1]:443", "::1",
		"https://example.com", "example.com/path", "example.com:0", "example.com:70000", "example.com:http",
		"localhost", "edge", "-bad.example.com", "exa mple.com", "169.254.169.254"} {
		if r, err := ParseAllowRule(in); err == nil {
			t.Errorf("%q was accepted as %+v", in, r)
		}
	}
}

func TestAllowRuleMatches(t *testing.T) {
	tests := []struct {
		rule string
		host string
		port int
		want bool
	}{
		{"registry.npmjs.org", "registry.npmjs.org", 443, true},
		{"registry.npmjs.org", "registry.npmjs.org", 80, true},
		{"registry.npmjs.org", "REGISTRY.npmjs.org.", 443, true},
		{"registry.npmjs.org", "registry.npmjs.org", 22, false},
		{"registry.npmjs.org", "evil-registry.npmjs.org", 443, false},
		{"registry.npmjs.org", "npmjs.org", 443, false},
		{"*.githubusercontent.com", "raw.githubusercontent.com", 443, true},
		{"*.githubusercontent.com", "a.b.githubusercontent.com", 443, true},
		{"*.githubusercontent.com", "githubusercontent.com", 443, false},
		{"*.githubusercontent.com", "evilgithubusercontent.com", 443, false},
		{"github.com:22", "github.com", 22, true},
		{"github.com:22", "github.com", 443, false},
	}
	for _, tc := range tests {
		r, err := ParseAllowRule(tc.rule)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Matches(tc.host, tc.port); got != tc.want {
			t.Errorf("rule %q, %s:%d: got %v, want %v", tc.rule, tc.host, tc.port, got, tc.want)
		}
	}
}

func TestManifestRejectsBadAllowRules(t *testing.T) {
	_, err := Parse([]byte("version: 1\nname: n\nduration: 1m\nnetwork:\n  allow: [registry.npmjs.org, 10.0.0.1, \"*\"]\n"))
	if err == nil || strings.Count(err.Error(), "network.allow") != 2 {
		t.Errorf("want two network.allow errors, got %v", err)
	}
}

func TestAgentModels(t *testing.T) {
	base := "version: 1\nname: m\nduration: 1m\n"
	m, err := Parse([]byte(base + "agent: {model: qwen2.5:7b}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Agent.AllowedModels(); len(got) != 1 || got[0] != "qwen2.5:7b" {
		t.Errorf("model only: %v", got)
	}
	m, _ = Parse([]byte(base + "agent: {model: claude-opus-5-5, small_model: claude-haiku-4-5}\n"))
	if got := m.Agent.AllowedModels(); len(got) != 2 {
		t.Errorf("model and small model: %v", got)
	}
	m, _ = Parse([]byte(base))
	if got := m.Agent.AllowedModels(); got != nil {
		t.Errorf("no model means any: %v", got)
	}
	for _, bad := range []string{
		"agent: {small_model: claude-haiku-4-5}\n",
		"agent: {model: 'two words'}\n",
		"agent: {model: 'a,b'}\n",
	} {
		if _, err := Parse([]byte(base + bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestDefaultImageFollowsTheHarness(t *testing.T) {
	for harness, want := range map[string]string{
		"pi": "agent-workspace/pi:latest", "opencode": "agent-workspace/opencode:latest",
		"claude-code": "agent-workspace/claude-code:latest", "codex": "agent-workspace/claude-code:latest",
	} {
		m, err := Parse([]byte("version: 1\nname: m\nduration: 1m\nagent: {harnesses: [" + harness + "], model: m}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if m.Workspace.Image != want {
			t.Errorf("%s: image %q, want %q", harness, m.Workspace.Image, want)
		}
	}
	m, _ := Parse([]byte("version: 1\nname: m\nduration: 1m\nworkspace: {image: mine:1}\nagent: {harnesses: [pi], model: m}\n"))
	if m.Workspace.Image != "mine:1" {
		t.Errorf("an image the manifest names was replaced: %q", m.Workspace.Image)
	}
}

func TestToolServicesValidation(t *testing.T) {
	base := "version: 1\nname: m\nduration: 1m\ntools:\n  services:\n"
	if _, err := Parse([]byte(base + "    - {name: company, url: 'http://127.0.0.1:7070/tools', token: t, mcp: true}\n")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"    - {name: Company, url: 'http://x'}\n",
		"    - {name: c, url: 'ftp://x'}\n",
		"    - {name: c, url: 'http://x'}\n    - {name: c, url: 'http://y'}\n",
	} {
		if _, err := Parse([]byte(base + bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
