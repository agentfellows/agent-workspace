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
