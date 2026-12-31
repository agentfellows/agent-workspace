package manifest

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseValidAppliesDefaults(t *testing.T) {
	m, err := Parse([]byte(`
version: 1
name: demo
duration: 75m
agent: {harnesses: [opencode], model: m}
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

func TestTheAgentIsNamed(t *testing.T) {
	for _, agent := range []string{"", "agent: {model: m}\n", "agent: {harnesses: []}\n"} {
		_, err := Parse([]byte("version: 1\nname: x\nduration: 1m\n" + agent))
		if err == nil || !strings.Contains(err.Error(), "agent.harnesses: required") {
			t.Errorf("%q: %v", agent, err)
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
	m, err := Parse([]byte("version: 1\nname: p\nduration: 1m\nagent: {harnesses: [claude-code]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Agent.Permissions.Mode != PermissionsDefault || m.Agent.Permissions.IsSet() {
		t.Errorf("default permissions %+v", m.Agent.Permissions)
	}

	m, err = Parse([]byte("version: 1\nname: p\nduration: 1m\nagent:\n  harnesses: [claude-code]\n  permissions:\n    mode: full\n    allow: [Read, \"Bash(git *)\"]\n    deny: [\"Bash(curl *)\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p := m.Agent.Permissions; p.Mode != PermissionsFull || len(p.Allow) != 2 || len(p.Deny) != 1 || !p.IsSet() {
		t.Errorf("parsed permissions %+v", p)
	}

	_, err = Parse([]byte("version: 1\nname: p\nduration: 1m\nagent:\n  harnesses: [claude-code]\n  permissions:\n    mode: yolo\n    allow: [\"Read,Write\"]\n    deny: [\"\"]\n"))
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
	_, err := Parse([]byte("version: 1\nname: n\nduration: 1m\nagent: {harnesses: [claude-code]}\nnetwork:\n  allow: [registry.npmjs.org, 10.0.0.1, \"*\"]\n"))
	if err == nil || strings.Count(err.Error(), "network.allow") != 2 {
		t.Errorf("want two network.allow errors, got %v", err)
	}
}

func TestAgentModels(t *testing.T) {
	base := "version: 1\nname: m\nduration: 1m\n"
	m, err := Parse([]byte(base + "agent: {harnesses: [claude-code], model: qwen2.5:7b}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Agent.AllowedModels(); len(got) != 1 || got[0] != "qwen2.5:7b" {
		t.Errorf("model only: %v", got)
	}
	m, _ = Parse([]byte(base + "agent: {harnesses: [claude-code], model: claude-opus-5-5, small_model: claude-haiku-4-5}\n"))
	if got := m.Agent.AllowedModels(); len(got) != 2 {
		t.Errorf("model and small model: %v", got)
	}
	m, _ = Parse([]byte(base + "agent: {harnesses: [claude-code]}\n"))
	if got := m.Agent.AllowedModels(); got != nil {
		t.Errorf("no model means any: %v", got)
	}
	for _, bad := range []string{
		"agent: {harnesses: [claude-code], small_model: claude-haiku-4-5}\n",
		"agent: {harnesses: [claude-code], model: 'two words'}\n",
		"agent: {harnesses: [claude-code], model: 'a,b'}\n",
	} {
		if _, err := Parse([]byte(base + bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestAgentEffort(t *testing.T) {
	base := "version: 1\nname: m\nduration: 1m\n"
	m, err := Parse([]byte(base + "agent: {harnesses: [claude-code], model: claude-opus-5-5, effort: xhigh}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Agent.Effort != "xhigh" {
		t.Errorf("effort %q", m.Agent.Effort)
	}
	_, err = Parse([]byte(base + "agent: {harnesses: [claude-code], effort: deep}\n"))
	if err == nil || !strings.Contains(err.Error(), "agent.effort") {
		t.Errorf("an unknown effort was accepted: %v", err)
	}
}

func TestDefaultImageFollowsTheHarness(t *testing.T) {
	for harness, want := range map[string]string{
		"pi": "agent-workspace/pi:latest", "opencode": "agent-workspace/opencode:latest",
		"kodelet":     "agent-workspace/kodelet:latest",
		"goose":       "agent-workspace/goose:latest",
		"codex":       "agent-workspace/codex:latest",
		"claude-code": "agent-workspace/claude-code:latest", "gemini-cli": "",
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
	base := "version: 1\nname: m\nduration: 1m\nagent: {harnesses: [claude-code]}\ntools:\n  services:\n"
	if _, err := Parse([]byte(base + "    - {name: company, url: 'http://127.0.0.1:7070/tools', token: t, mcp: true, tools: [greet, time.now]}\n")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"    - {name: Company, url: 'http://x'}\n",
		"    - {name: c, url: 'ftp://x'}\n",
		"    - {name: c, url: 'http://x'}\n    - {name: c, url: 'http://y'}\n",
		"    - {name: c, url: 'http://x', tools: []}\n",
		"    - {name: c, url: 'http://x', tools: ['two words']}\n",
		"    - {name: c, url: 'http://x', tools: ['']}\n",
		"  mcp: {allow: [c]}\n",
	} {
		if _, err := Parse([]byte(base + bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestInputsValidation(t *testing.T) {
	const sum = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	base := "version: 1\nname: m\nduration: 1m\nagent: {harnesses: [claude-code]}\ninputs:\n  token: t\n  files:\n"
	file := func(name, u string, bytes int, digest string) string {
		return fmt.Sprintf("    - {name: %q, url: %q, bytes: %d, sha256: %q, type: text/plain}\n", name, u, bytes, digest)
	}
	m, err := Parse([]byte(base + file("brief.pdf", "https://app.example/v1/runs/42/inputs/0", 4, sum)))
	if err != nil {
		t.Fatal(err)
	}
	if f := m.Inputs.Files[0]; m.Inputs.Token != "t" || f.Name != "brief.pdf" || f.Bytes != 4 || f.SHA256 != sum || f.Type != "text/plain" {
		t.Errorf("parsed %+v", m.Inputs)
	}
	var eleven, big string
	for i := 0; i < 11; i++ {
		eleven += file(fmt.Sprintf("f%d", i), "http://x/a", 1, sum)
	}
	for i := 0; i < 3; i++ {
		big += file(fmt.Sprintf("f%d", i), "http://x/a", 20<<20, sum)
	}
	for _, bad := range []string{
		file("a/b", "http://x/a", 1, sum),
		file("..", "http://x/a", 1, sum),
		file("", "http://x/a", 1, sum),
		file("a", "http://x/a", 1, sum) + file("a", "http://x/b", 1, sum),
		file("a", "ftp://x/a", 1, sum),
		file("a", "http:///a", 1, sum),
		file("a", "http://x/a", 0, sum),
		file("a", "http://x/a", 20<<20+1, sum),
		file("a", "http://x/a", 1, strings.ToUpper(sum)),
		file("a", "http://x/a", 1, "abc"),
		eleven,
		big,
	} {
		if _, err := Parse([]byte(base + bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// git and the sandbox's command would read these as options.
func TestWorkspaceValuesAreNotOptions(t *testing.T) {
	for _, field := range []string{"repository", "commit", "image"} {
		_, err := Parse([]byte("version: 1\nname: demo\nduration: 5m\nagent: {harnesses: [claude-code]}\nworkspace:\n  " + field + ": --upload-pack=x\n"))
		if err == nil || !strings.Contains(err.Error(), "workspace."+field) {
			t.Errorf("%s: %v", field, err)
		}
	}
}

func TestAgentBuiltins(t *testing.T) {
	base := "version: 1\nname: m\nduration: 1m\n"
	m, err := Parse([]byte(base + "agent: {harnesses: [claude-code], builtins: files}\n"))
	if err != nil || m.Agent.Builtins != BuiltinsFiles {
		t.Fatalf("builtins %q, %v", m.Agent.Builtins, err)
	}
	for _, tc := range []struct{ agent, want string }{
		{"{builtins: some}", "must be one of none, files, shell"},
		{"{harnesses: [pi], builtins: files}", "pi needs its shell"},
		{"{builtins: none, commands: {check: desk}}", "no shell for agent.commands.check"},
	} {
		if _, err := Parse([]byte(base + "agent: " + tc.agent + "\n")); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.agent, err, tc.want)
		}
	}
}

func TestSubagentsChecked(t *testing.T) {
	base := "version: 1\nname: s\nduration: 5m\nagent:\n  harnesses: [%s]\n  model: m\n  subagents: %s\nbudget:\n  tokens: 1000\n"
	for _, c := range []struct {
		harness, subagents string
		ok                 bool
	}{
		{"claude-code", "harness", true},
		{"goose", "off", true},
		{"pi", "harness", false},
		{"kodelet", "harness", false},
		{"opencode", "sometimes", false},
	} {
		_, err := Parse([]byte(fmt.Sprintf(base, c.harness, c.subagents)))
		if (err == nil) != c.ok {
			t.Errorf("%s/%s: %v", c.harness, c.subagents, err)
		}
	}
}

func TestValidationMessagesComeInTheSameOrder(t *testing.T) {
	src := `version: 1
name: demo
duration: 5m
workspace:
  repository: -a
  commit: -b
  image: -c
agent:
  model: "a b"
  small_model: "c d"
  permissions:
    allow: ["", "x,y"]
    deny: ["", "z,w"]
`
	var first string
	for i := 0; i < 30; i++ {
		_, err := Parse([]byte(src))
		if err == nil {
			t.Fatal("expected error")
		}
		if i == 0 {
			first = err.Error()
			continue
		}
		if err.Error() != first {
			t.Fatalf("messages differ between runs:\n%s\n---\n%s", first, err)
		}
	}
}

func TestTheHashIsOfTheTextAsGiven(t *testing.T) {
	text := "version: 1\nname: a\nduration: 1m\nagent: {harnesses: [claude-code]}\n"
	m, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(text))); m.SHA256 != want {
		t.Errorf("%s, want %s", m.SHA256, want)
	}
	if _, err := Parse([]byte(text + "sha256: abc\n")); err == nil {
		t.Error("a session file can set its own hash")
	}
}
