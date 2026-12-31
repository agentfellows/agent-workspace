package session

import (
	"encoding/json"
	"slices"

	"github.com/agentfellows/agent-workspace/internal/manifest"
)

// openCode is OpenCode, through its own provider for Anthropic or for OpenAI.
var openCode = harness{name: "opencode", needsModel: true, openAI: true, args: openCodeArgs, env: openCodeEnv("anthropic"), openAIEnv: openCodeEnv("openai")}

func openCodeArgs(a manifest.Agent, headless bool, format string, _ []manifest.ToolService) (args []string, permsApplied bool) {
	p := a.Permissions
	if headless {
		// The prompt arrives on stdin, never in args, so it stays out of
		// the record.
		args = append(args, "run")
		if format != FormatText {
			args = append(args, "--format", "json")
		}
		if p.Mode == manifest.PermissionsFull {
			args = append(args, "--auto")
		}
	}
	// Tool patterns are not mapped for OpenCode yet.
	return args, len(p.Allow) == 0 && len(p.Deny) == 0
}

func openCodeEnv(provider string) func(manifest.Agent, string, []manifest.ToolService) map[string]string {
	return func(a manifest.Agent, small string, tools []manifest.ToolService) map[string]string {
		return openCodeSettings(provider, a, small, tools)
	}
}

func openCodeSettings(provider string, a manifest.Agent, small string, tools []manifest.ToolService) map[string]string {
	// OpenCode's built-in provider, pointed at the gateway: its
	// SDK ships with OpenCode, so nothing is fetched. OpenCode fills in the
	// address and the session token from the environment, so the
	// configuration holds no secret.
	known := models(a.Model, small)
	if provider == "openai" {
		// OpenCode sends one when it names a session, and OpenAI's newer
		// models refuse the request for it.
		for _, m := range known {
			m.(map[string]any)["temperature"] = false
		}
	}
	cfg := map[string]any{
		"$schema":     "https://opencode.ai/config.json",
		"autoupdate":  false,
		"share":       "disabled",
		"model":       provider + "/" + a.Model,
		"small_model": provider + "/" + small,
		"provider": map[string]any{provider: map[string]any{
			"options": map[string]string{
				"baseURL": "{env:ANTHROPIC_BASE_URL}/v1",
				"apiKey":  "{env:ANTHROPIC_API_KEY}",
			},
			"models": known,
		}},
	}
	if mcp := openCodeMCP(tools); len(mcp) > 0 {
		cfg["mcp"] = mcp
	}
	checked := a.Commands.Check != ""
	denied := slices.Clone(openCodeDenied[a.Builtins])
	switch a.Subagents {
	case manifest.SubagentsHarness:
		// Its subagents, kept to the level's tools, as they inherit
		// its permissions (RFC 0031).
		denied = slices.DeleteFunc(denied, func(p string) bool { return p == openCodeSubagentTool })
	case manifest.SubagentsOff:
		if !slices.Contains(denied, openCodeSubagentTool) {
			denied = append(denied, openCodeSubagentTool)
		}
	}
	if len(denied) > 0 {
		// What the level leaves out, denied to every agent (RFC 0029).
		perm := map[string]any{}
		for _, p := range denied {
			perm[p] = "deny"
		}
		cfg["permission"] = perm
	}
	if checked {
		// Its own shell denied to every agent, and agent-workspace's in
		// its place, which asks the service first (RFC 0028).
		cfg["plugin"] = []string{"file://" + OpenCodeShellPlugin}
		perm, _ := cfg["permission"].(map[string]any)
		if perm == nil {
			perm = map[string]any{}
		}
		perm["bash"] = "deny"
		cfg["permission"] = perm
	}
	b, _ := json.Marshal(cfg)
	env := map[string]string{
		"OPENCODE_CONFIG_CONTENT": string(b),
		// No model catalogue, plugin installs, update checks or language
		// server downloads: each is a call the edge would refuse.
		"OPENCODE_DISABLE_MODELS_FETCH":    "1",
		"OPENCODE_DISABLE_DEFAULT_PLUGINS": "1",
		"OPENCODE_DISABLE_AUTOUPDATE":      "1",
		"OPENCODE_DISABLE_LSP_DOWNLOAD":    "1",
		"OPENCODE_DISABLE_SHARE":           "1",
	}
	if checked {
		env["AW_COMMANDS_CHECK"] = a.Commands.Check
	}
	if checked || a.Builtins != "" {
		// No opencode.json or .opencode folder from the workspace: a
		// plugin, tool or MCP server there would run the agent's own
		// code in OpenCode, past these settings.
		env["OPENCODE_DISABLE_PROJECT_CONFIG"] = "1"
	}
	return env
}

// openCodeSubagentTool is OpenCode's subagent tool, and its permission.
const openCodeSubagentTool = "task"

// openCodeDenied are OpenCode's permissions each level denies (RFC 0029).
// Its skill tool reads the skills the session gives, so it stays.
var openCodeDenied = map[string][]string{
	manifest.BuiltinsNone:  {"read", "edit", "glob", "grep", "list", "bash", "task", "webfetch", "websearch", "lsp"},
	manifest.BuiltinsFiles: {"bash", "webfetch", "websearch"},
}

// OpenCodeShellPlugin is where the OpenCode image keeps agent-workspace's
// checked shell (RFC 0028).
const OpenCodeShellPlugin = "/usr/local/lib/agent-workspace/opencode-shell.js"

func models(ids ...string) map[string]any {
	out := map[string]any{}
	for _, id := range ids {
		out[id] = map[string]any{"name": id, "tool_call": true}
	}
	return out
}

// openCodeMCP is OpenCode's mcp configuration for the tool services, filled
// in from the environment like its provider.
func openCodeMCP(tools []manifest.ToolService) map[string]any {
	out := map[string]any{}
	for _, t := range tools {
		out[t.Name] = map[string]any{
			"type":    "remote",
			"url":     "{env:ANTHROPIC_BASE_URL}/tools/" + t.Name + "/mcp",
			"headers": map[string]string{"Authorization": "Bearer {env:ANTHROPIC_API_KEY}"},
			"enabled": true,
			// OpenCode gives a call 60 seconds unless told: a service may
			// hold one for minutes, as AgentFellows holds a subagent's
			// (RFC 0031).
			"timeout": toolCallTimeoutMS,
		}
	}
	return out
}
