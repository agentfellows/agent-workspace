# RFC 0012: OpenCode and pi as headless harnesses

- **Status:** Accepted · implemented
- **Created:** 2026-10-05
- **Component:** `internal/session`, `internal/manifest`, `images/opencode`, `images/pi`
- **Related:** [RFC 0008](0008-headless-sessions.md) (headless sessions), [RFC 0011](0011-harness-settings.md) (harness settings and the local-model comparison), [RFC 0003](0003-model-gateway.md)

## Summary

Two more harnesses can run headless: OpenCode and pi. Both reach the model through the
session's gateway in the Anthropic Messages format, so the gateway meters and limits them
exactly as it does Claude Code, and no second wire format is needed. Each has its own
sandbox image, chosen from the manifest's harness when no image is named.

## Motivation

Claude Code is the strongest harness on Claude models and a heavy one: its fixed prompt
and tool definitions are about 13,500 tokens before any work. On a small local model that
prompt is most of the cost. RFC 0011's comparison found OpenCode four to five times faster
with about 2.5 times fewer tokens on the same tasks. pi is thinner still: four tools (read,
bash, edit, write) and a short prompt. Applications that run many short tasks on cheap or
local models need a thin harness, and owners should be able to choose.

## Design

### Choosing a harness

```yaml
agent:
  harnesses: [pi]           # or opencode, or claude-code
  model: qwen2.5:7b         # required for opencode and pi
  permissions: {mode: full}
```

| | Claude Code | OpenCode | pi |
|---|---|---|---|
| Image (when none is named) | `agent-workspace/claude-code` | `agent-workspace/opencode` | `agent-workspace/pi` |
| Headless command | `claude --print --output-format <f>` | `opencode run`, plus `--format json` | `aw-pi -p`, plus `--mode json` |
| Prompt | stdin | stdin | stdin |
| `agent.model` | optional | **required** | **required** |
| How it reaches the gateway | `ANTHROPIC_BASE_URL` | its built-in Anthropic provider, from `OPENCODE_CONFIG_CONTENT` | a provider `aw` of type `anthropic-messages`, written by `aw-pi` |
| `permissions.mode: full` | `--dangerously-skip-permissions` | `--auto` | always: pi never asks |
| `permissions.allow`, `deny` | mapped | not mapped: recorded as unenforced | not mapped: recorded as unenforced |
| Quieting | `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` | model catalogue, plugins, updates, LSP downloads and sharing off | `PI_OFFLINE=1` |

The prompt always arrives on stdin, so it never appears in the `argv` recorded in
`harness.started`.

### Configuration without files in the workspace

Both harnesses read their model configuration from places the agent's workspace does not
hold, and neither configuration contains a secret:

- **OpenCode** takes its whole configuration from `OPENCODE_CONFIG_CONTENT`. It points
  OpenCode's built-in Anthropic provider at `{env:ANTHROPIC_BASE_URL}/v1` with
  `{env:ANTHROPIC_API_KEY}`, which OpenCode fills in from the environment the sandbox
  already sets. The provider's SDK ships with OpenCode, so nothing is downloaded.
- **pi** reads `models.json` from its agent directory. The image's `aw-pi` launcher writes
  it at start, from `ANTHROPIC_BASE_URL`, `AW_MODEL` and `AW_SMALL_MODEL`, with `apiKey`
  naming the variable that holds the session token rather than the token itself. Then it
  starts pi with `--provider aw --model <model>`.

### Why a model is required

OpenCode and pi reach the gateway through a provider defined for the session, and a
provider must list its models. Claude Code can fall back on its own default. The gateway
then enforces the model for all three (RFC 0011).

### pi needs an isolating sandbox

pi has no permission prompts: it acts without asking whatever the manifest says. Like
`permissions.mode: full`, it is refused with a sandbox that does not isolate the
filesystem (`--sandbox=none`).

## Alternatives considered

- **The OpenAI-compatible format for OpenCode and pi.** Their usual setup for local models,
  and RFC 0011's comparison found it no better. It would need the gateway's second metering
  adapter. The Anthropic format reuses what exists.
- **Writing configuration files into the workspace.** Simple, but the agent could read and
  change them, and they would be committed with its work.
- **One image with every harness.** Simpler to name, but every session would carry all
  three, and an image's name would no longer say what it runs.

## Security considerations

- The configuration in the environment holds no secret; the session token stays in
  `ANTHROPIC_API_KEY`, as for Claude Code.
- pi's lack of prompts is contained by the sandbox, as for any harness: permissions inside
  the sandbox are not the boundary (ADR 0004).
- Tool allow and deny patterns are not mapped for OpenCode or pi, and say so as
  `policy.unenforced: agent.permissions`.

## Implementation status

Built on 2026-10-05, with tests for each harness's command, settings, model requirement
and default image.

Checked in the Docker sandbox with egress denied, through `aw serve` to `qwen2.5:7b` on
Ollama 0.35, with the task "create hi.txt containing hello": all three completed, wrote the
file, and were served only `qwen2.5:7b`.

| Harness | Version | Time |
|---|---|---|
| pi | 0.73.1 | 2 s |
| OpenCode | 1.18.34 | 3 to 9 s |
| Claude Code | 2.1.289 | 40 s |

Known: OpenCode still makes one call to `registry.npmjs.org` at start, which the edge
refuses and records. It does not affect the session, and its source was not found in
OpenCode's debug log.
