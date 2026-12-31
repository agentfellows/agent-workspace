package session

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/upstream"
)

func TestHarnessEnv(t *testing.T) {
	env := harnessEnv("claude-code", "", manifest.Agent{})
	if env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] != "1" || env["ANTHROPIC_MODEL"] != "" {
		t.Errorf("no model: %v", env)
	}
	env = harnessEnv("claude-code", "", manifest.Agent{Model: "qwen2.5:7b"})
	if env["ANTHROPIC_MODEL"] != "qwen2.5:7b" || env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "qwen2.5:7b" {
		t.Errorf("background model should default to the model: %v", env)
	}
	env = harnessEnv("claude-code", "", manifest.Agent{Model: "claude-opus-5-5", SmallModel: "claude-haiku-4-5"})
	if env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "claude-haiku-4-5" {
		t.Errorf("small model: %v", env)
	}
	env = harnessEnv("opencode", "", manifest.Agent{Model: "qwen2.5:7b"})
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
	if strings.Contains(env["OPENCODE_CONFIG_CONTENT"], "plugin") || env["OPENCODE_DISABLE_PROJECT_CONFIG"] != "" || env["AW_COMMANDS_CHECK"] != "" {
		t.Errorf("an unchecked session got the checked shell: %v", env)
	}
	env = harnessEnv("pi", "", manifest.Agent{Model: "qwen2.5:7b"})
	if env["AW_MODEL"] != "qwen2.5:7b" || env["AW_SMALL_MODEL"] != "qwen2.5:7b" || env["PI_OFFLINE"] != "1" {
		t.Errorf("pi env: %v", env)
	}
	if env := harnessEnv("gemini-cli", "", manifest.Agent{Model: "x"}); env != nil {
		t.Errorf("unknown harness got %v", env)
	}
	// The session's own token always wins over anything the harness settings hold.
	if e := sessionEnv("aw-sess-1", "http://edge:8080", "claude-code", "", manifest.Agent{}, nil); e["ANTHROPIC_API_KEY"] != "aw-sess-1" || e[SessionTokenEnv] != "aw-sess-1" ||
		e["ANTHROPIC_BASE_URL"] != "http://edge:8080" {
		t.Errorf("session env: %v", e)
	}
}

func TestToolServiceSettings(t *testing.T) {
	tools := []manifest.ToolService{{Name: "company", URL: "http://127.0.0.1:7070/tools", Token: "secret-token"}, {Name: "files", URL: "http://x"}}
	argv, _, err := harnessCommand("claude-code", true, FormatText, manifest.Agent{}, tools...)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, `--mcp-config {"mcpServers":{"company":{"headers":{"Authorization":"Bearer ${AW_SESSION_TOKEN}"},"type":"http","url":"${ANTHROPIC_BASE_URL}/tools/company/mcp"},"files":{"headers":{"Authorization":"Bearer ${AW_SESSION_TOKEN}"},"type":"http","url":"${ANTHROPIC_BASE_URL}/tools/files/mcp"}}}`) {
		t.Errorf("claude argv: %s", joined)
	}
	if strings.Contains(joined, "secret-token") {
		t.Errorf("argv holds the service token: %s", joined)
	}
	env := harnessEnv("opencode", "", manifest.Agent{Model: "m"}, tools...)
	if env["AW_TOOLS"] != "company,files" || !strings.Contains(env["OPENCODE_CONFIG_CONTENT"], `"url":"{env:ANTHROPIC_BASE_URL}/tools/company/mcp"`) ||
		!strings.Contains(env["OPENCODE_CONFIG_CONTENT"], `"url":"{env:ANTHROPIC_BASE_URL}/tools/files/mcp"`) ||
		strings.Contains(env["OPENCODE_CONFIG_CONTENT"], "secret-token") {
		t.Errorf("opencode env: %v", env)
	}
	if env := harnessEnv("pi", "", manifest.Agent{Model: "m"}, tools...); env["AW_TOOLS"] != "company,files" {
		t.Errorf("pi env: %v", env)
	}
}

func TestKodeletEnvHoldsNoToken(t *testing.T) {
	env := harnessEnv("kodelet", "", manifest.Agent{Model: "claude-sonnet-4-6"})
	if env["AW_MODEL"] != "claude-sonnet-4-6" || env["AW_SMALL_MODEL"] != "claude-sonnet-4-6" {
		t.Errorf("kodelet env: %v", env)
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Error("the kodelet env sets the key; the session sets it last")
	}
}

// A session that checks its commands gives OpenCode and Kodelet
// agent-workspace's shell in place of their own (RFC 0028).
func TestCheckedShellEnv(t *testing.T) {
	a := manifest.Agent{Model: "m", Commands: manifest.Commands{Check: "desk"}}
	env := harnessEnv("opencode", "", a)
	var cfg struct {
		Plugin     []string          `json:"plugin"`
		Permission map[string]string `json:"permission"`
	}
	if err := json.Unmarshal([]byte(env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Plugin) != 1 || cfg.Plugin[0] != "file://"+OpenCodeShellPlugin || cfg.Permission["bash"] != "deny" {
		t.Errorf("opencode config: %s", env["OPENCODE_CONFIG_CONTENT"])
	}
	if env["AW_COMMANDS_CHECK"] != "desk" || env["OPENCODE_DISABLE_PROJECT_CONFIG"] != "1" {
		t.Errorf("opencode env: %v", env)
	}
	if env := harnessEnv("kodelet", "", a); env["AW_COMMANDS_CHECK"] != "desk" {
		t.Errorf("kodelet env: %v", env)
	}
	if env := harnessEnv("kodelet", "", manifest.Agent{Model: "m"}); env["AW_COMMANDS_CHECK"] != "" {
		t.Errorf("unchecked kodelet env: %v", env)
	}
}

// goose's environment names the model and the level, and holds no token:
// aw-tool goose-config writes the rest (RFC 0030).
func TestGooseEnv(t *testing.T) {
	a := manifest.Agent{Model: "m", Builtins: manifest.BuiltinsShell, Commands: manifest.Commands{Check: "desk"}}
	env := harnessEnv("goose", "", a)
	if env["AW_MODEL"] != "m" || env["AW_BUILTINS"] != "shell" || env["AW_COMMANDS_CHECK"] != "desk" {
		t.Errorf("goose env: %v", env)
	}
	if env["GOOSE_DISABLE_KEYRING"] == "" || env["CONTEXT_FILE_NAMES"] != `["AGENTS.md"]` {
		t.Errorf("goose env: %v", env)
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Error("the goose env sets the key; the session sets it last")
	}
	if env := harnessEnv("goose", "", manifest.Agent{Model: "m"}); env["AW_BUILTINS"] != "" || env["AW_COMMANDS_CHECK"] != "" {
		t.Errorf("goose env with no level: %v", env)
	}
}

func TestOpenCodeWithOpenAI(t *testing.T) {
	a := manifest.Agent{Model: "gpt-5.6-sol", SmallModel: "gpt-5.5", Builtins: manifest.BuiltinsFiles}
	var cfg struct {
		Model      string            `json:"model"`
		Small      string            `json:"small_model"`
		Provider   map[string]any    `json:"provider"`
		Permission map[string]string `json:"permission"`
	}
	content := harnessEnv("opencode", upstream.KindOpenAI, a)["OPENCODE_CONFIG_CONTENT"]
	if err := json.Unmarshal([]byte(content), &cfg); err != nil {
		t.Fatal(err)
	}
	if strings.Count(content, `"temperature":false`) != 2 {
		t.Error("OpenCode would send a temperature, which OpenAI's newer models refuse")
	}
	if cfg.Model != "openai/gpt-5.6-sol" || cfg.Small != "openai/gpt-5.5" || len(cfg.Provider) != 1 || cfg.Provider["openai"] == nil {
		t.Errorf("opencode config: %s", content)
	}
	if cfg.Permission["bash"] != "deny" {
		t.Errorf("the level is not applied: %s", content)
	}
}
