package session

import (
	"fmt"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/manifest"
	"github.com/agentfellows/agent-workspace/internal/upstream"
)

// Output formats a headless harness can be asked for.
const (
	FormatText       = "text"
	FormatJSON       = "json"
	FormatStreamJSON = "stream-json"
)

// harness is what a session has to know of an agent: how to start it, and how
// to tell it about the model and the tools. Each has a file of its own.
type harness struct {
	name string // as in a manifest
	// needsModel is for one that reaches the gateway through a provider of its
	// own configuration, which must name its model (RFC 0012).
	needsModel bool
	// neverAsks is for one with no permission prompts of its own. It acts
	// without asking whatever the manifest says, so it runs only in a sandbox
	// that isolates the filesystem.
	neverAsks bool
	// openAI is for one that can use OpenAI's Responses API (RFC 0038).
	openAI bool
	// onlyOpenAI is for one that can use nothing else.
	onlyOpenAI bool
	// args follow its command. permsApplied is false when it has no settings
	// for the manifest's permissions.
	args func(a manifest.Agent, headless bool, format string, tools []manifest.ToolService) (args []string, permsApplied bool)
	// env is its environment. small is the model for its background work.
	env func(a manifest.Agent, small string, tools []manifest.ToolService) map[string]string
	// openAIEnv is its environment for OpenAI's models, when that is another.
	openAIEnv func(a manifest.Agent, small string, tools []manifest.ToolService) map[string]string
}

// harnesses are the ones that can run with no terminal. The others that a
// manifest may name are started with their command alone.
var harnesses = []harness{claudeCode, openCode, pi, kodelet, goose, codex, talkHarness}

// talkHarness has no command: the session itself holds the conversation.
var talkHarness = harness{name: TalkHarness, needsModel: true}

func harnessNamed(name string) (h harness, ok bool) {
	for _, h := range harnesses {
		if h.name == name {
			return h, true
		}
	}
	return harness{}, false
}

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
	h, ok := harnessNamed(name)
	if !ok {
		if headless {
			names := make([]string, len(harnesses))
			for i, h := range harnesses {
				names[i] = h.name
			}
			return nil, false, fmt.Errorf("headless sessions are not supported for harness %q yet (supported: %s)",
				name, strings.Join(names, ", "))
		}
		return []string{bin}, false, nil
	}
	if h.needsModel && a.Model == "" {
		return nil, false, fmt.Errorf("harness %q needs agent.model: it reaches the gateway through a provider that must name its model", name)
	}
	if h.args == nil {
		// Nothing runs in the sandbox, so there is nothing for the
		// permissions to govern.
		return nil, true, nil
	}
	argv, permsApplied = h.args(a, headless, format, tools)
	return append([]string{bin}, argv...), permsApplied, nil
}

// actsWithoutAsking reports whether a harness that always acts without
// asking still honours the permissions: nothing is set, or full permissions
// without allow or deny rules, which it cannot map. Otherwise the gap is
// recorded as policy.unenforced.
func actsWithoutAsking(p manifest.Permissions) bool {
	full := p.Mode == manifest.PermissionsFull && len(p.Allow) == 0 && len(p.Deny) == 0
	return !p.IsSet() || full
}

func validFormat(f string) bool {
	return f == FormatText || f == FormatJSON || f == FormatStreamJSON
}

// harnessEnv returns environment settings that tell the harness which models
// to ask for and keep it from making calls of its own outside its model
// requests. The gateway enforces the models whatever the harness does with
// these. kind is the upstream's.
func harnessEnv(name, kind string, a manifest.Agent, tools ...manifest.ToolService) map[string]string {
	small := a.SmallModel
	if small == "" {
		small = a.Model
	}
	var env map[string]string
	h, _ := harnessNamed(name)
	switch {
	case kind == upstream.KindOpenAI && h.openAIEnv != nil:
		env = h.openAIEnv(a, small, tools)
	case h.env != nil:
		env = h.env(a, small, tools)
	}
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

// toolCallTimeoutMS is how long Claude Code and OpenCode wait for a tool
// service's answer, in milliseconds: the 5 minutes aw-tool gives a call.
// Both give 60 seconds unless told, and OpenCode 1.18.34 ends any call at 5
// minutes whatever it is told (RFC 0031).
const toolCallTimeoutMS = 5 * 60 * 1000
