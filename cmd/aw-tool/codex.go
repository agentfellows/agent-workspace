package main

// Codex's settings (RFC 0038).
//
//	aw-tool codex-config       Codex's config.toml for this session
//	aw-tool codex-flags        settings for its command line, one a line
//	aw-tool codex-models       its list of models, from stdin, for a session
//	                           whose level allows no files
//	aw-tool codex-extension s  a checked shell and read, as goose has them
//
// aw-codex writes the first into an empty folder before it starts Codex.

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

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
	// builtins is agent.builtins; empty keeps Codex's own tools.
	builtins string
	// check names the service that checks commands; empty checks none.
	check string
}

// restricted is whether some of Codex's own tools are off.
func (c codexSetup) restricted() bool {
	return c.check != "" || c.builtins == "none" || c.builtins == "files"
}

// codexFlags are the settings that a project's own must not change. Codex
// reads those of its command line last.
func codexFlags(c codexSetup) []string {
	flags := []string{"model=" + c.model, "web_search=disabled"}
	if !c.restricted() {
		return flags
	}
	// A project can define subagents with settings of their own, so there are
	// none.
	flags = append(flags, "features.shell_tool=false", "features.hooks=false", "features.multi_agent=false", "agents.enabled=false")
	if c.builtins == "none" && c.check == "" {
		flags = append(flags, "features.view_image=false", "features.goals=false")
	}
	return flags
}

// codexModels takes apply_patch, which writes files, from every model in
// Codex's own list: it has no setting that turns it off.
func codexModels(in io.Reader, out io.Writer) error {
	var list struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.NewDecoder(in).Decode(&list); err != nil {
		return err
	}
	if len(list.Models) == 0 {
		return errors.New("codex listed no models")
	}
	for _, m := range list.Models {
		if _, ok := m["apply_patch_tool_type"]; !ok {
			return errors.New("codex's list of models does not say who has apply_patch")
		}
		m["apply_patch_tool_type"] = nil
	}
	return json.NewEncoder(out).Encode(list)
}

// codexConfig is Codex's config.toml for the session. It holds no secret:
// Codex reads the session token from AW_SESSION_TOKEN.
func codexConfig(c codexSetup) map[string]any {
	features := map[string]bool{}
	for _, name := range codexOff {
		features[name] = false
	}
	// Trusted, so that Codex reads the project's AGENTS.md and does not ask a
	// person about the folder. That lets the project bring settings, hooks and
	// MCP servers, which run commands that nobody checks, so not in a session
	// with limits. There aw-codex gives Codex the AGENTS.md itself.
	trust := "trusted"
	if c.restricted() {
		trust = "untrusted"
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
		"projects": map[string]any{workspaceDir: map[string]string{"trust_level": trust}},
	}
	if c.effort != "" {
		cfg["model_reasoning_effort"] = c.effort
	}
	servers := map[string]any{}
	if c.check != "" || c.builtins == "files" {
		args := []string{"codex-extension"}
		if c.check != "" {
			args = append(args, c.check)
		}
		servers[gooseExtensionName(c.services)] = map[string]any{
			"command": "aw-tool",
			"args":    args,
			// Codex gives an MCP server only the variables named here.
			"env_vars":                    []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "AW_TOOLS"},
			"tool_timeout_sec":            codexToolTimeout,
			"default_tools_approval_mode": "approve",
		}
	}
	if len(c.services) > 0 {
		for _, s := range c.services {
			servers[s] = map[string]any{
				"url":                  c.base + "/tools/" + s + "/mcp",
				"bearer_token_env_var": "AW_SESSION_TOKEN",
				"tool_timeout_sec":     codexToolTimeout,
				// Nobody is asked: the owner chose the service.
				"default_tools_approval_mode": "approve",
			}
		}
	}
	if len(servers) > 0 {
		cfg["mcp_servers"] = servers
	}
	return cfg
}

// codexSession is this session's setup, from the variables the session sets.
func codexSession(base string, services []string) (codexSetup, error) {
	model := os.Getenv("AW_MODEL")
	if model == "" {
		return codexSetup{}, errors.New("AW_MODEL is not set; the manifest must set agent.model for codex")
	}
	if base == "" {
		return codexSetup{}, errors.New("ANTHROPIC_BASE_URL is not set; this is not an Agent Workspace session")
	}
	return codexSetup{model: model, base: base, effort: os.Getenv("AW_EFFORT"), services: services,
		builtins: os.Getenv("AW_BUILTINS"), check: os.Getenv("AW_COMMANDS_CHECK")}, nil
}

// codexCommand answers aw-codex.
func codexCommand(what, base string, services []string, in io.Reader, out io.Writer) (int, error) {
	c, err := codexSession(base, services)
	if err != nil {
		return 1, err
	}
	switch what {
	case "codex-config":
		err = toml.NewEncoder(out).Encode(codexConfig(c))
	case "codex-flags":
		_, err = io.WriteString(out, strings.Join(codexFlags(c), "\n")+"\n")
	case "codex-models":
		err = codexModels(in, out)
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}
