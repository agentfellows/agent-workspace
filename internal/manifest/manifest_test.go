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
