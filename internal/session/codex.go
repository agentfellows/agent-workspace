package session

import "github.com/agentfellows/agent-workspace/internal/manifest"

// codex is started by aw-codex (RFC 0038).
var codex = harness{name: "codex", needsModel: true, neverAsks: true, openAI: true, onlyOpenAI: true, args: codexArgs, env: codexEnv}

func codexArgs(a manifest.Agent, headless bool, format string, _ []manifest.ToolService) (args []string, permsApplied bool) {
	// Codex prints JSON lines in its own shape for json and stream-json, and
	// only its answer for text.
	if headless {
		args = append(args, "--format", format)
	}
	return args, actsWithoutAsking(a.Permissions)
}

func codexEnv(a manifest.Agent, _ string, _ []manifest.ToolService) map[string]string {
	// aw-tool codex-config writes Codex's settings from these.
	env := map[string]string{"AW_MODEL": a.Model}
	if a.Effort != "" {
		env["AW_EFFORT"] = a.Effort
	}
	if a.Commands.Check != "" {
		env["AW_COMMANDS_CHECK"] = a.Commands.Check
	}
	if a.Builtins != "" {
		env["AW_BUILTINS"] = a.Builtins
	}
	return env
}
