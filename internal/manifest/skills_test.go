package manifest

import (
	"fmt"
	"strings"
	"testing"
)

func TestSkillsValidation(t *testing.T) {
	const sum = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	base := "version: 1\nname: m\nduration: 1m\nagent: {harnesses: [claude-code]}\nskills:\n  token: t\n  files:\n"
	file := func(path string, bytes int) string {
		return fmt.Sprintf("    - {path: %q, url: 'https://app.example/s', bytes: %d, sha256: %q}\n", path, bytes, sum)
	}
	m, err := Parse([]byte(base + file("brand-voice/SKILL.md", 4) + file("brand-voice/examples/one.md", 4)))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Skills.Files) != 2 || m.Skills.Token != "t" || SkillOf(m.Skills.Files[1].Path) != "brand-voice" {
		t.Errorf("parsed %+v", m.Skills)
	}
	var many string
	for i := 0; i < MaxSkillFiles+1; i++ {
		many += file(fmt.Sprintf("s/f%d.md", i), 1)
	}
	for name, bad := range map[string]string{
		"no skill file":      file("brand-voice/notes.md", 1),
		"no folder":          file("SKILL.md", 1),
		"capital name":       file("Brand/SKILL.md", 1),
		"climbs out":         file("s/SKILL.md", 1) + file("s/../x.md", 1),
		"hidden file":        file("s/SKILL.md", 1) + file("s/.env", 1),
		"absolute":           file("/s/SKILL.md", 1),
		"twice":              file("s/SKILL.md", 1) + file("s/SKILL.md", 1),
		"too big":            file("s/SKILL.md", MaxSkillBytes+1),
		"empty":              file("s/SKILL.md", 0),
		"too many":           file("s/SKILL.md", 1) + many,
		"skill file too low": file("s/SKILL.md", 1) + file("t/x/SKILL.md", 1),
	} {
		if _, err := Parse([]byte(base + bad)); err == nil {
			t.Errorf("%s: accepted %q", name, strings.TrimSpace(bad))
		}
	}
}

func TestCommandsValidation(t *testing.T) {
	base := "version: 1\nname: m\nduration: 1m\ntools:\n  services:\n    - {name: desk, url: 'https://app.example/tools'}\n"
	ok := base + "agent:\n  harnesses: [claude-code]\n  commands:\n    check: desk\n"
	m, err := Parse([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if m.Agent.Commands.Check != "desk" {
		t.Errorf("parsed %+v", m.Agent.Commands)
	}
	// OpenCode and Kodelet are given a checked shell (RFC 0028).
	if _, err := Parse([]byte(base + "agent:\n  harnesses: [opencode, kodelet]\n  model: m\n  commands:\n    check: desk\n")); err != nil {
		t.Errorf("opencode and kodelet: %v", err)
	}
	for name, bad := range map[string]string{
		"not a service":      base + "agent:\n  harnesses: [claude-code]\n  commands:\n    check: other\n",
		"harness without":    base + "agent:\n  harnesses: [claude-code, pi]\n  commands:\n    check: desk\n",
		"no services at all": "version: 1\nname: m\nduration: 1m\nagent:\n  harnesses: [claude-code]\n  commands:\n    check: desk\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "agent.commands.check") {
			t.Errorf("%s: err %v", name, err)
		}
	}
}
