package session

import "github.com/agentfellows/agent-workspace/internal/manifest"

// kodelet is started by aw-kodelet, which writes its configuration.
var kodelet = harness{name: "kodelet", needsModel: true, neverAsks: true, args: kodeletArgs, env: kodeletEnv}

func kodeletArgs(a manifest.Agent, headless bool, format string, _ []manifest.ToolService) (args []string, permsApplied bool) {
	// aw-kodelet runs `kodelet run`, which reads the prompt from stdin
	// and never asks. Kodelet prints only text, so for json and
	// stream-json aw-kodelet gives its answer as one JSON line.
	if headless && format != FormatText {
		args = append(args, "--json")
	}
	// It acts without asking, which is what full permissions ask for;
	// its tool restrictions are not mapped yet.
	return args, actsWithoutAsking(a.Permissions)
}

func kodeletEnv(a manifest.Agent, small string, _ []manifest.ToolService) map[string]string {
	// aw-kodelet writes the profile from these and ANTHROPIC_BASE_URL;
	// the session token stays in ANTHROPIC_API_KEY, out of the file.
	env := map[string]string{
		"AW_MODEL":       a.Model,
		"AW_SMALL_MODEL": small,
	}
	if a.Commands.Check != "" {
		// aw-kodelet then turns Kodelet's shell off and allows only
		// agent-workspace's, which asks this service (RFC 0028).
		env["AW_COMMANDS_CHECK"] = a.Commands.Check
	}
	if a.Builtins != "" {
		// aw-kodelet allows only the level's tools (RFC 0029).
		env["AW_BUILTINS"] = a.Builtins
	}
	return env
}
