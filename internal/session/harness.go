package session

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/manifest"
)

// Output formats a headless harness can be asked for.
const (
	FormatText       = "text"
	FormatJSON       = "json"
	FormatStreamJSON = "stream-json"
)

// headlessHarnesses are the harnesses that can run with no terminal.
var headlessHarnesses = []string{"claude-code", "opencode", "pi", "kodelet", "goose", TalkHarness}

// needsModel lists harnesses that reach the gateway through a provider of
// their own configuration, which must name its model (RFC 0012).
var needsModel = map[string]bool{"opencode": true, "pi": true, "kodelet": true, "goose": true, TalkHarness: true}

// neverAsks lists harnesses with no permission prompts of their own: they act
// without asking whatever the manifest says, so they run only in a sandbox
// that isolates the filesystem.
var neverAsks = map[string]bool{"pi": true, "kodelet": true, "goose": true}

// claudeFirstRun answers what Claude Code asks a person the first time it
// starts: a theme, whether to use the API key it finds, and whether to trust
// the folder. Without the answers it also checks that it can reach
// api.anthropic.com itself, which a sandbox does not let it do, and exits.
// The key it is told to use is the session's token, known by its last 20
// characters. Run only inside a sandbox, never in the owner's own home.
const claudeFirstRun = `[ -e "$HOME/.claude.json" ] || printf '{"hasCompletedOnboarding":true,"customApiKeyResponses":{"approved":["%s"],"rejected":[]},"projects":{"/workspace":{"hasTrustDialogAccepted":true}}}' "$(printf %s "$ANTHROPIC_API_KEY" | tail -c 20)" > "$HOME/.claude.json"`

// harnessCommand returns the argv that launches a harness. In headless mode the
// harness reads its prompt from stdin, prints its result and exits.
//
// permsApplied reports whether the manifest's permissions were turned into
// harness settings. When it is false and permissions were set, the caller
// records the gap as policy.unenforced. See docs/rfcs/0008-headless-sessions.md
// and docs/rfcs/0012-thin-harnesses.md.
func harnessCommand(name string, headless bool, format string, a manifest.Agent, tools ...manifest.ToolService) (argv []string, permsApplied bool, err error) {
	bin, ok := manifest.KnownHarnesses[name]
	if !ok {
		return nil, false, fmt.Errorf("unknown harness %q", name)
	}
	if headless && !slices.Contains(headlessHarnesses, name) {
		return nil, false, fmt.Errorf("headless sessions are not supported for harness %q yet (supported: %s)",
			name, strings.Join(headlessHarnesses, ", "))
	}
	if needsModel[name] && a.Model == "" {
		return nil, false, fmt.Errorf("harness %q needs agent.model: it reaches the gateway through a provider that must name its model", name)
	}
	if name == TalkHarness {
		// No command: the session itself holds the conversation, and there
		// is nothing on the host for permissions to govern.
		return nil, true, nil
	}
	p := a.Permissions
	argv = []string{bin}
	switch name {
	case "claude-code":
		// Claude Code signs the commits and pull requests it writes as its
		// own, whatever model the session runs. The work is the owner's, so
		// these lines are left out. Settings given on the command line hold
		// even with no settings file read (--setting-sources below).
		settings := claudeSettings
		if p.Mode == manifest.PermissionsFull && !headless {
			settings = claudeFullSettings
		}
		argv = append(argv, "--settings", settings)
		if headless {
			argv = append(argv, "--print", "--output-format", format)
			if format == FormatStreamJSON {
				// Claude Code refuses stream-json in print mode without it.
				argv = append(argv, "--verbose")
			}
		}
		if p.Mode == manifest.PermissionsFull {
			argv = append(argv, "--dangerously-skip-permissions")
		}
		if len(p.Allow) > 0 {
			argv = append(argv, "--allowedTools", strings.Join(p.Allow, ","))
		}
		deny := p.Deny
		if a.Subagents == manifest.SubagentsOff {
			// Its subagents, one or several at once (RFC 0031).
			deny = append(slices.Clone(deny), claudeSubagentTools...)
		}
		if len(deny) > 0 {
			argv = append(argv, "--disallowedTools", strings.Join(deny, ","))
		}
		if cfg := claudeMCPConfig(tools); cfg != "" {
			argv = append(argv, "--mcp-config", cfg)
		}
		if a.Builtins != "" {
			// Only the session's MCP services, and no settings file of a
			// user's, the project's or the workspace's: the managed
			// settings, which check commands, still apply (RFC 0029).
			argv = append(argv, "--strict-mcp-config", "--setting-sources", "")
			if t, ok := claudeTools[a.Builtins]; ok {
				if a.Subagents == manifest.SubagentsHarness {
					// Its subagents have the level's tools: they inherit
					// these (RFC 0031).
					t += "," + claudeSubagentTools[0]
				}
				argv = append(argv, "--tools", t)
			}
		}
		return argv, true, nil

	case "opencode":
		if headless {
			// The prompt arrives on stdin, never in argv, so it stays out of
			// the record.
			argv = append(argv, "run")
			if format != FormatText {
				argv = append(argv, "--format", "json")
			}
			if p.Mode == manifest.PermissionsFull {
				argv = append(argv, "--auto")
			}
		}
		// Tool patterns are not mapped for OpenCode yet.
		return argv, len(p.Allow) == 0 && len(p.Deny) == 0, nil

	case "pi":
		if headless {
			argv = append(argv, "-p")
			if format != FormatText {
				argv = append(argv, "--mode", "json")
			}
		}
		// pi has no permission settings: it never asks.
		return argv, !p.IsSet(), nil

	case "kodelet":
		// aw-kodelet runs `kodelet run`, which reads the prompt from stdin
		// and never asks. Kodelet prints only text, so for json and
		// stream-json aw-kodelet gives its answer as one JSON line.
		if headless && format != FormatText {
			argv = append(argv, "--json")
		}
		// It acts without asking, which is what full permissions ask for;
		// its tool restrictions are not mapped yet.
		return argv, actsWithoutAsking(p), nil

	case "goose":
		// aw-goose runs `goose run`, which reads the prompt from stdin and
		// never asks (RFC 0030). It prints JSON lines in its own shape for
		// json and stream-json, and only its answer for text.
		if headless {
			argv = append(argv, "--format", format)
		}
		// Its own tool permissions are not mapped: it acts without asking,
		// which is what full permissions ask for.
		return argv, actsWithoutAsking(p), nil
	}
	if headless {
		return nil, false, fmt.Errorf("headless sessions are not supported for harness %q yet", name)
	}
	return argv, false, nil
}

// actsWithoutAsking reports whether a harness that always acts without
// asking still honours the permissions: nothing is set, or full permissions
// without allow or deny rules, which it cannot map. Otherwise the gap is
// recorded as policy.unenforced.
func actsWithoutAsking(p manifest.Permissions) bool {
	full := p.Mode == manifest.PermissionsFull && len(p.Allow) == 0 && len(p.Deny) == 0
	return !p.IsSet() || full
}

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

func validFormat(f string) bool {
	return f == FormatText || f == FormatJSON || f == FormatStreamJSON
}

// harnessEnv returns environment settings that tell the harness which models
// to ask for and keep it from making calls of its own outside its model
// requests. The gateway enforces the models whatever the harness does with
// these.
func harnessEnv(name string, a manifest.Agent, tools ...manifest.ToolService) map[string]string {
	env := harnessModelEnv(name, a, tools)
	if len(tools) > 0 {
		if env == nil {
			env = map[string]string{}
		}
		// aw-tool, in every image, calls these at $ANTHROPIC_BASE_URL/tools/<name>/mcp.
		names := make([]string, len(tools))
		for i, t := range tools {
			names[i] = t.Name
		}
		env["AW_TOOLS"] = strings.Join(names, ",")
	}
	return env
}

func harnessModelEnv(name string, a manifest.Agent, tools []manifest.ToolService) map[string]string {
	small := a.SmallModel
	if small == "" {
		small = a.Model
	}
	switch name {
	case "claude-code":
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

	case "opencode":
		// OpenCode's built-in Anthropic provider, pointed at the gateway: its
		// SDK ships with OpenCode, so nothing is fetched. OpenCode fills in the
		// address and the session token from the environment, so the
		// configuration holds no secret.
		cfg := map[string]any{
			"$schema":     "https://opencode.ai/config.json",
			"autoupdate":  false,
			"share":       "disabled",
			"model":       "anthropic/" + a.Model,
			"small_model": "anthropic/" + small,
			"provider": map[string]any{"anthropic": map[string]any{
				"options": map[string]string{
					"baseURL": "{env:ANTHROPIC_BASE_URL}/v1",
					"apiKey":  "{env:ANTHROPIC_API_KEY}",
				},
				"models": models(a.Model, small),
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

	case "pi":
		return map[string]string{
			"AW_MODEL":       a.Model,
			"AW_SMALL_MODEL": small,
			// No update checks, package checks or install telemetry.
			"PI_OFFLINE": "1",
		}

	case "kodelet":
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

	case "goose":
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
	return nil
}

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

// toolCallTimeoutMS is how long Claude Code and OpenCode wait for a tool
// service's answer, in milliseconds: the 5 minutes aw-tool gives a call.
// Both give 60 seconds unless told, and OpenCode 1.18.34 ends any call at 5
// minutes whatever it is told (RFC 0031).
const toolCallTimeoutMS = 5 * 60 * 1000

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
