package session

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/manifest"
)

// claudeCode is Anthropic's Claude Code.
var claudeCode = harness{name: "claude-code", args: claudeCodeArgs, env: claudeCodeEnv}

func claudeCodeArgs(a manifest.Agent, headless bool, format string, tools []manifest.ToolService) (args []string, permsApplied bool) {
	p := a.Permissions
	// Claude Code signs the commits and pull requests it writes as its
	// own, whatever model the session runs. The work is the owner's, so
	// these lines are left out. Settings given on the command line hold
	// even with no settings file read (--setting-sources below).
	settings := claudeSettings
	if p.Mode == manifest.PermissionsFull && !headless {
		settings = claudeFullSettings
	}
	args = append(args, "--settings", settings)
	if headless {
		args = append(args, "--print", "--output-format", format)
		if format == FormatStreamJSON {
			// Claude Code refuses stream-json in print mode without it.
			args = append(args, "--verbose")
		}
	}
	if p.Mode == manifest.PermissionsFull {
		args = append(args, "--dangerously-skip-permissions")
	}
	if len(p.Allow) > 0 {
		args = append(args, "--allowedTools", strings.Join(p.Allow, ","))
	}
	deny := p.Deny
	if a.Subagents == manifest.SubagentsOff {
		// Its subagents, one or several at once (RFC 0031).
		deny = append(slices.Clone(deny), claudeSubagentTools...)
	}
	if len(deny) > 0 {
		args = append(args, "--disallowedTools", strings.Join(deny, ","))
	}
	if cfg := claudeMCPConfig(tools); cfg != "" {
		args = append(args, "--mcp-config", cfg)
	}
	if a.Builtins != "" {
		// Only the session's MCP services, and no settings file of a
		// user's, the project's or the workspace's: the managed
		// settings, which check commands, still apply (RFC 0029).
		args = append(args, "--strict-mcp-config", "--setting-sources", "")
		if t, ok := claudeTools[a.Builtins]; ok {
			if a.Subagents == manifest.SubagentsHarness {
				// Its subagents have the level's tools: they inherit
				// these (RFC 0031).
				t += "," + claudeSubagentTools[0]
			}
			args = append(args, "--tools", t)
		}
	}
	return args, true
}

func claudeCodeEnv(a manifest.Agent, small string, _ []manifest.ToolService) map[string]string {
	env := map[string]string{
		// Claude Code otherwise reaches Anthropic directly for telemetry
		// and update checks, which the edge refuses and records every time.
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		// It gives an MCP tool call 60 seconds unless told: a service
		// may hold one for minutes, as AgentFellows holds a subagent's
		// (RFC 0031). The 5 minutes aw-tool gives a call.
		"MCP_TOOL_TIMEOUT": strconv.Itoa(toolCallTimeoutMS),
	}
	if a.Model != "" {
		env["ANTHROPIC_MODEL"] = a.Model
		env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = small // its background model
		env["ANTHROPIC_SMALL_FAST_MODEL"] = small    // the older name for it
	}
	return env
}

// claudeFirstRun answers what Claude Code asks a person the first time it
// starts: a theme, whether to use the API key it finds, and whether to trust
// the folder. Without the answers it also checks that it can reach
// api.anthropic.com itself, which a sandbox does not let it do, and exits.
// The key it is told to use is the session's token, known by its last 20
// characters. Run only inside a sandbox, never in the owner's own home.
const claudeFirstRun = `[ -e "$HOME/.claude.json" ] || printf '{"hasCompletedOnboarding":true,"customApiKeyResponses":{"approved":["%s"],"rejected":[]},"projects":{"/workspace":{"hasTrustDialogAccepted":true}}}' "$(printf %s "$ANTHROPIC_API_KEY" | tail -c 20)" > "$HOME/.claude.json"`

// claudeSettings is given to every Claude Code session: empty attribution
// text, so no Co-Authored-By trailer in a commit and no "Generated with"
// line in a pull request.
const claudeSettings = `{"attribution":{"commit":"","pr":""}}`

// claudeFullSettings is claudeSettings for a session at a terminal with
// permissions.mode: full. Claude Code opens such a session with a warning whose
// first choice is "No, exit", so a person who presses Enter ends it. The owner
// has already chosen the mode in the manifest, and it runs only in a sandbox
// that isolates the filesystem, so the warning is left out.
const claudeFullSettings = `{"attribution":{"commit":"","pr":""},"skipDangerousModePermissionPrompt":true}`

// claudeTools are Claude Code's built-in tools at each level (RFC 0029),
// for --tools; shell keeps its defaults. Its Skill tool reads the skills
// the session gives, so every level keeps it.
var claudeTools = map[string]string{
	manifest.BuiltinsNone:  "Skill",
	manifest.BuiltinsFiles: "Read,Write,Edit,Glob,Grep,NotebookEdit,TodoWrite,Skill",
}

// claudeSubagentTools are Claude Code's subagent tools in 2.1.346: Agent,
// called Task before, and Workflow, which runs several (RFC 0031).
var claudeSubagentTools = []string{"Agent", "Task", "Workflow"}

// claudeMCPConfig is the --mcp-config for the tool services, which are all
// MCP servers (RFC 0014).
// Claude Code expands ${VAR} in it, so the address and the session token
// come from the sandbox's environment and the recorded argv holds neither.
// The token is read from AW_SESSION_TOKEN: Claude Code 2.1.346 expands
// ${ANTHROPIC_API_KEY} to nothing there, and the gateway then refuses
// every call.
func claudeMCPConfig(tools []manifest.ToolService) string {
	servers := map[string]any{}
	for _, t := range tools {
		servers[t.Name] = map[string]any{
			"type":    "http",
			"url":     "${ANTHROPIC_BASE_URL}/tools/" + t.Name + "/mcp",
			"headers": map[string]string{"Authorization": "Bearer ${" + SessionTokenEnv + "}"},
		}
	}
	if len(servers) == 0 {
		return ""
	}
	b, _ := json.Marshal(map[string]any{"mcpServers": servers})
	return string(b)
}
