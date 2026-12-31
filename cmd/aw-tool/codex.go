package main

// Codex's settings (RFC 0038).
//
//	aw-tool codex-config    Codex's config.toml for this session
//
// aw-codex writes them into an empty folder before it starts Codex.

import (
	"errors"
	"io"
	"os"

	"github.com/BurntSushi/toml"
)

// codexToolTimeout is the longest Codex waits for one tool call, in seconds,
// as goose does.
const codexToolTimeout = gooseToolTimeout

// codexOff are the features of Codex 0.180.0 that reach OpenAI or the internet
// by themselves, or need a desktop. The gateway and the sandbox refuse such
// calls whatever is set here: turned off, Codex does not try.
var codexOff = []string{
	"apps", "plugins", "remote_plugin", "image_generation", "tool_suggest", "skill_mcp_dependency_install",
	"browser_use", "computer_use", "in_app_browser", "statsig_gates",
	// The gateway reads each request, so it is not to be compressed.
	"enable_request_compression",
}

// codexSetup is what the settings are written from.
type codexSetup struct {
	model, base, effort string
	services            []string
}

// codexConfig is Codex's config.toml for the session. It holds no secret:
// Codex reads the session token from AW_SESSION_TOKEN.
func codexConfig(c codexSetup) map[string]any {
	features := map[string]bool{}
	for _, name := range codexOff {
		features[name] = false
	}
	cfg := map[string]any{
		"model":          c.model,
		"model_provider": "aw",
		"web_search":     "disabled",
		// It never asks: nobody may be there to answer, and the session is in
		// a sandbox already.
		"approval_policy":             "never",
		"sandbox_mode":                "danger-full-access",
		"check_for_update_on_startup": false,
		"analytics":                   map[string]bool{"enabled": false},
		"feedback":                    map[string]bool{"enabled": false},
		"features":                    features,
		"model_providers": map[string]any{"aw": map[string]any{
			"name":     "Agent Workspace",
			"base_url": c.base + "/v1",
			"env_key":  "AW_SESSION_TOKEN",
			"wire_api": "responses",
			// It shortens a long conversation itself: OpenAI's way of doing it
			// is one the gateway does not let through.
			"capabilities": map[string]string{"remote_compaction": "unsupported"},
		}},
		// Trusted, so that Codex reads the project's AGENTS.md and does not ask a
		// person about the folder. The project's own settings are read too.
		"projects": map[string]any{workspaceDir: map[string]string{"trust_level": "trusted"}},
	}
	if c.effort != "" {
		cfg["model_reasoning_effort"] = c.effort
	}
	if len(c.services) > 0 {
		servers := map[string]any{}
		for _, s := range c.services {
			servers[s] = map[string]any{
				"url":                  c.base + "/tools/" + s + "/mcp",
				"bearer_token_env_var": "AW_SESSION_TOKEN",
				"tool_timeout_sec":     codexToolTimeout,
			}
		}
		cfg["mcp_servers"] = servers
	}
	return cfg
}

// writeCodexConfig prints the settings for this session, from the variables
// the session sets.
func writeCodexConfig(base string, services []string, out io.Writer) (int, error) {
	model := os.Getenv("AW_MODEL")
	if model == "" {
		return 1, errors.New("AW_MODEL is not set; the manifest must set agent.model for codex")
	}
	if base == "" {
		return 1, errors.New("ANTHROPIC_BASE_URL is not set; this is not an Agent Workspace session")
	}
	if err := toml.NewEncoder(out).Encode(codexConfig(codexSetup{model: model, base: base, effort: os.Getenv("AW_EFFORT"), services: services})); err != nil {
		return 1, err
	}
	return 0, nil
}
