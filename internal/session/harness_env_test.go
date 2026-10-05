package session

import (
	"encoding/json"
	"strings"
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
	env = harnessEnv("opencode", manifest.Agent{Model: "qwen2.5:7b"})
	var cfg struct {
		Model      string `json:"model"`
		SmallModel string `json:"small_model"`
		Provider   map[string]struct {
			NPM     string            `json:"npm"`
			Options map[string]string `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	prov := cfg.Provider["anthropic"]
	if cfg.Model != "anthropic/qwen2.5:7b" || prov.NPM != "" || prov.Options["apiKey"] != "{env:ANTHROPIC_API_KEY}" ||
		prov.Options["baseURL"] != "{env:ANTHROPIC_BASE_URL}/v1" {
		t.Errorf("opencode config: %s", env["OPENCODE_CONFIG_CONTENT"])
	}
	if strings.Contains(env["OPENCODE_CONFIG_CONTENT"], "aw-sess") {
		t.Error("the opencode config holds a token")
	}
	env = harnessEnv("pi", manifest.Agent{Model: "qwen2.5:7b"})
	if env["AW_MODEL"] != "qwen2.5:7b" || env["AW_SMALL_MODEL"] != "qwen2.5:7b" || env["PI_OFFLINE"] != "1" {
		t.Errorf("pi env: %v", env)
	}
	if env := harnessEnv("codex", manifest.Agent{Model: "x"}); env != nil {
		t.Errorf("unknown harness got %v", env)
	}
	// The session's own token always wins over anything the harness settings hold.
	if e := sessionEnv("aw-sess-1", "claude-code", manifest.Agent{}); e["ANTHROPIC_API_KEY"] != "aw-sess-1" {
		t.Errorf("session env: %v", e)
	}
}
