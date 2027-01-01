# RFC 0028: A checked shell for OpenCode

- **Status:** Accepted · built
- **Created:** 2026-12-14
- **Component:** `internal/manifest`, `internal/session`, `cmd/aw-tool`, `images/opencode`
- **Related:** [RFC 0027](0027-commands-checked-by-a-tool-service.md) (commands checked by a tool service), [RFC 0012](0012-thin-harnesses.md) (OpenCode), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md)

## Summary

`agent.commands.check` (RFC 0027) works on OpenCode too. It is not given a hook around its own shell: its shell tool is turned off, and it is given one shell tool, `shell`, that agent-workspace provides as a plugin. The tool asks the service before each command, runs it only when the answer is `run`, and tells the service what it printed. If the tool cannot be loaded, the harness has no shell at all: a failure takes the shell away, never the check.

## Motivation

OpenCode can stop a tool call from a plugin, as Claude Code's hook does, but it carries on when the code that would stop it fails. OpenCode 1.18 logs a plugin that fails to load and starts without it; its `tool.execute.before` hook then never runs.

A check that the agent can make disappear, and that lets commands through when it does, is not one. Providing the shell from the same code that checks it closes that gap.

## Design

### 1. `aw-tool run-command <service>`

Reads `{command, cwd, timeout}` as JSON on stdin; asks `agent-workspace/check_command` with the command, the folder and its scripts, as `check-command` does; runs it with `bash -c` in `cwd` only when the answer is `run`; sends `agent-workspace/command_ran`; and prints `{ran, reason, output, exit}`. `timeout` is in seconds, 120 unless given, at most 600. The output, stdout and stderr together, is cut to its last 64 KB. A check that cannot be made refuses the command, as in RFC 0027.

### 2. OpenCode

When `agent.commands.check` is set, the session's OpenCode configuration (`OPENCODE_CONFIG_CONTENT`):

- loads the plugin `/usr/local/lib/agent-workspace/opencode-shell.js`, in the image and read-only, which defines the tool `shell` (one argument, `command`) and runs `aw-tool run-command` for it;
- sets `permission.bash` to `deny`, which hides OpenCode's own shell from every agent, subagents included; `--auto` does not approve a denied permission. The plugin also refuses a `bash` call from its `tool.execute.before`, should one reach it.

The session also sets `OPENCODE_DISABLE_PROJECT_CONFIG=1`, so no `opencode.json` and no `.opencode` folder in the workspace is read: a plugin or custom tool there would run code of the agent's own in OpenCode's process, before any check, and could change a command after it was checked. The workspace's `AGENTS.md` is still read. `AW_COMMANDS_CHECK` names the service for the plugin.

### 3. What stays the same

The protocol, the record (`commands.checked`, the gateway's `tool.request`) and the refusal of `--sandbox none` are RFC 0027's. pi has no way to stop or provide a tool and is still refused the setting.

## Alternatives considered

- **Hooks only,** OpenCode's `tool.execute.before`, as with Claude Code. It fails open when its code is not there or does not answer (Motivation).
- **A shell run by the server,** reached through the gateway and run in the sandbox by agent-workspace. It would need a way into a running sandbox that agent-workspace does not have, and gains nothing over a tool in the sandbox whose absence means no shell.

## Security considerations

- **The check is applied inside the sandbox,** as Claude Code's is (ADR 0004); the sandbox stays the boundary, and the decision is made outside it by the service.
- **Ending the shell's process ends the shell,** not the check: OpenCode's plugin code lives in its own process.
- **The tool runs what the service allowed,** with the folder and limits it was asked with. A command that runs a script runs whatever the script says when it runs.
- **OpenCode without the workspace's configuration** loses a project's own agents, commands and settings for a checked session; that is the price of keeping code the agent wrote out of OpenCode's process.

## Implementation status

Built on 2026-12-14: `aw-tool run-command`; the OpenCode plugin in `images/opencode`; the OpenCode settings in `internal/session`; OpenCode allowed with `agent.commands.check` in `internal/manifest`. Tested with a fake service, and on 2026-12-14 with OpenCode 1.18.34 in the Docker sandbox, a scripted stand-in model and a real tool service: it was offered `shell` and no `bash`; a command the service allowed ran and its output was reported; `rm -rf /workspace/data` was refused with the service's reason, and a later `ls` found the folder still there.
