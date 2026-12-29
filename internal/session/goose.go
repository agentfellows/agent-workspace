package session

import "github.com/agentfellows/agent-workspace/internal/manifest"

// goose is started by aw-goose (RFC 0030).
var goose = harness{name: "goose", needsModel: true, neverAsks: true, args: gooseArgs, env: gooseEnv}

func gooseArgs(a manifest.Agent, headless bool, format string, _ []manifest.ToolService) (args []string, permsApplied bool) {
	// aw-goose runs `goose run`, which reads the prompt from stdin and
	// never asks (RFC 0030). It prints JSON lines in its own shape for
	// json and stream-json, and only its answer for text.
	if headless {
		args = append(args, "--format", format)
	}
	// Its own tool permissions are not mapped: it acts without asking,
	// which is what full permissions ask for.
	return args, actsWithoutAsking(a.Permissions)
}

func gooseEnv(a manifest.Agent, _ string, _ []manifest.ToolService) map[string]string {
	// aw-tool goose-config writes goose's configuration from these and
	// ANTHROPIC_BASE_URL; the session token stays in ANTHROPIC_API_KEY
	// and AW_SESSION_TOKEN, out of the file (RFC 0030).
	env := map[string]string{
		"AW_MODEL": a.Model,
		// No keyring in a sandbox, and no background model call to
		// name a session it does not keep.
		"GOOSE_DISABLE_KEYRING":        "1",
		"GOOSE_DISABLE_SESSION_NAMING": "true",
		// The workspace's AGENTS.md, as OpenCode reads it; not
		// .goosehints.
		"CONTEXT_FILE_NAMES": `["AGENTS.md"]`,
	}
	if a.Commands.Check != "" {
		env["AW_COMMANDS_CHECK"] = a.Commands.Check
	}
	if a.Builtins != "" {
		env["AW_BUILTINS"] = a.Builtins
	}
	if a.Subagents != "" {
		env["AW_SUBAGENTS"] = a.Subagents
	}
	return env
}
