package manifest

import (
	"strings"
	"testing"
)

func TestWarmIsOptionalAndChecked(t *testing.T) {
	m, err := Parse([]byte("version: 1\nname: w\nduration: 1m\nagent: {harnesses: [claude-code]}\nwarm: {quiet: 5m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !m.IsWarm() || m.WarmLife() != DefaultWarmLife {
		t.Errorf("warm = %v, life %v", m.IsWarm(), m.WarmLife())
	}
	cold, err := Parse([]byte("version: 1\nname: c\nduration: 1m\nagent: {harnesses: [claude-code]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cold.IsWarm() {
		t.Error("a manifest without warm is not warm")
	}
	for _, bad := range []struct{ yaml, want string }{
		{"warm: {quiet: 10s}", "warm.quiet"},
		{"warm: {quiet: 31m}", "warm.quiet"},
		{"warm: {quiet: 10m, life: 5m}", "warm.life"},
		{"warm: {quiet: 10m, life: 25h}", "warm.life"},
		{"warm: {life: 1h}", "warm.quiet"},
		{"agent: {harnesses: [talk]}\nwarm: {quiet: 5m}", "talk session"},
	} {
		_, err := Parse([]byte("version: 1\nname: w\nduration: 1m\n" + bad.yaml + "\n"))
		if err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: want an error naming %q, got %v", bad.yaml, bad.want, err)
		}
	}
}

func TestTurnMismatchAllowsOnlyATurnsOwnFields(t *testing.T) {
	base := `version: 1
name: run-a
duration: 10m
agent: {harnesses: [claude-code]}
budget: {cost_usd: 1}
warm: {quiet: 5m}
tools:
  services:
    - {name: project, url: "http://127.0.0.1:9/mcp", token: first}
`
	session, err := Parse([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	turn, err := Parse([]byte(strings.NewReplacer(
		"run-a", "run-b", "10m", "20m", "cost_usd: 1", "cost_usd: 2", "first", "second").Replace(base) +
		"inputs:\n  token: t\n  files: [{name: a.txt, url: \"http://127.0.0.1:9/a\", bytes: 1, sha256: \"0000000000000000000000000000000000000000000000000000000000000000\"}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := TurnMismatch(session, turn); got != "" {
		t.Errorf("a turn changing only its own fields: mismatch %q", got)
	}
	for _, c := range []struct{ from, to, want string }{
		{"warm: {quiet: 5m}", "warm: {quiet: 5m}\nnetwork: {egress: allow}", "network"},
		{"warm: {quiet: 5m}", "warm: {quiet: 6m}", "warm"},
		{"http://127.0.0.1:9/mcp", "http://127.0.0.1:8/mcp", "tools"},
		{"name: project", "name: other", "tools"},
		{"token: first", "token: first, tools: [read]", "tools"},
		{"agent: {harnesses: [claude-code]}", "agent: {harnesses: [claude-code], model: other}", "agent"},
	} {
		other, err := Parse([]byte(strings.Replace(base, c.from, c.to, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if got := TurnMismatch(session, other); got != c.want {
			t.Errorf("%q -> %q: mismatch %q, want %q", c.from, c.to, got, c.want)
		}
	}
	if session.Tools.Services[0].Token != "first" {
		t.Error("comparing changed the session's manifest")
	}
}
