package session

import "github.com/agentfellows/agent-workspace/internal/manifest"

// pi has no permission settings, and never asks.
var pi = harness{name: "pi", needsModel: true, neverAsks: true, args: piArgs, env: piEnv}

func piArgs(a manifest.Agent, headless bool, format string, _ []manifest.ToolService) (args []string, permsApplied bool) {
	if headless {
		args = append(args, "-p")
		if format != FormatText {
			args = append(args, "--mode", "json")
		}
	}
	// pi has no permission settings: it never asks.
	return args, !a.Permissions.IsSet()
}

func piEnv(a manifest.Agent, small string, _ []manifest.ToolService) map[string]string {
	return map[string]string{
		"AW_MODEL":       a.Model,
		"AW_SMALL_MODEL": small,
		// No update checks, package checks or install telemetry.
		"PI_OFFLINE": "1",
	}
}
