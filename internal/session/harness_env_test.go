package session

import (
	"testing"

	"github.com/kannandreams/agent-workspace/internal/manifest"
)

func TestHarnessEnv(t *testing.T) {
	env := harnessEnv("claude-code", manifest.Agent{})
	if env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] != "1" || env["ANTHROPIC_MODEL"] != "" {
		t.Errorf("no model: %v", env)
	}
	env = harnessEnv("claude-code", manifest.Agent{Model: "qwen2.5:7b"})
	if env["ANTHROPIC_MODEL"] != "qwen2.5:7b" || env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "qwen2.5:7b" {
		t.Errorf("background model should default to the model: %v", env)
	}
	env = harnessEnv("claude-code", manifest.Agent{Model: "claude-opus-5-5", SmallModel: "claude-haiku-4-5"})
	if env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "claude-haiku-4-5" {
		t.Errorf("small model: %v", env)
	}
	if env := harnessEnv("codex", manifest.Agent{Model: "x"}); env != nil {
		t.Errorf("unknown harness got %v", env)
	}
	// The session's own token always wins over anything the harness settings hold.
	if e := sessionEnv("aw-sess-1", "claude-code", manifest.Agent{}); e["ANTHROPIC_API_KEY"] != "aw-sess-1" {
		t.Errorf("session env: %v", e)
	}
}
