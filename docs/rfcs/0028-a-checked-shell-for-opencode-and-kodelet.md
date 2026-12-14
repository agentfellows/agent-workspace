# RFC 0028: A checked shell for OpenCode and Kodelet

- **Status:** Accepted · built
- **Created:** 2026-12-14
- **Component:** `internal/manifest`, `internal/session`, `cmd/aw-tool`, `images/opencode`, `images/kodelet`
- **Related:** [RFC 0027](0027-commands-checked-by-a-tool-service.md) (commands checked by a tool service), [RFC 0012](0012-thin-harnesses.md) (OpenCode), [RFC 0021](0021-kodelet-harness.md) (Kodelet), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md)

## Summary

`agent.commands.check` (RFC 0027) works on OpenCode and Kodelet too. Neither is given a hook around its own shell: each has its own shell tool turned off and is given one shell tool, `shell`, that agent-workspace provides through the harness's extension mechanism. The tool asks the service before each command, runs it only when the answer is `run`, and tells the service what it printed. If the tool cannot be loaded, the harness has no shell at all: a failure takes the shell away, never the check.

## Motivation

Both harnesses can stop a tool call from a plugin or an extension, as Claude Code's hook does, but both carry on when the code that would stop it fails:

- **OpenCode** 1.18 logs a plugin that fails to load and starts without it; its `tool.execute.before` hook then never runs.
- **Kodelet** 0.8.33 runs a tool when an extension's `tool.call` handler errors or times out, outside its code mode. Its extension is a long-running process of the agent's own user, which the agent's shell can end.

A check that the agent can make disappear, and that lets commands through when it does, is not one. Providing the shell from the same code that checks it closes both.

## Design

### 1. `aw-tool run-command <service>`

Reads `{command, cwd, timeout}` as JSON on stdin; asks `agent-workspace/check_command` with the command, the folder and its scripts, as `check-command` does; runs it with `bash -c` in `cwd` only when the answer is `run`; sends `agent-workspace/command_ran`; and prints `{ran, reason, output, exit}`. `timeout` is in seconds, 120 unless given, at most 600. The output, stdout and stderr together, is cut to its last 64 KB. A check that cannot be made refuses the command, as in RFC 0027.

### 2. OpenCode

When `agent.commands.check` is set, the session's OpenCode configuration (`OPENCODE_CONFIG_CONTENT`):

- loads the plugin `/usr/local/lib/agent-workspace/opencode-shell.js`, in the image and read-only, which defines the tool `shell` (one argument, `command`) and runs `aw-tool run-command` for it;
- sets `permission.bash` to `deny`, which hides OpenCode's own shell from every agent, subagents included; `--auto` does not approve a denied permission. The plugin also refuses a `bash` call from its `tool.execute.before`, should one reach it.

The session also sets `OPENCODE_DISABLE_PROJECT_CONFIG=1`, so no `opencode.json` and no `.opencode` folder in the workspace is read: a plugin or custom tool there would run code of the agent's own in OpenCode's process, before any check, and could change a command after it was checked. The workspace's `AGENTS.md` is still read. `AW_COMMANDS_CHECK` names the service for the plugin.

### 3. Kodelet

When `agent.commands.check` is set, `aw-kodelet` adds to the configuration it writes:

```yaml
allowed_tools: [shell, file_read, file_write, file_edit, apply_patch, grep_tool, glob_tool, web_fetch, view_image, skill]
extensions:
  enabled: true
  global_dir: /usr/local/lib/agent-workspace/kodelet-extensions
  local_dir: /usr/local/lib/agent-workspace/kodelet-extensions
  allow: [/usr/local/lib/agent-workspace/kodelet-extensions/aw]
```

- `allowed_tools` leaves out Kodelet's `bash` and `code_execute`. Extension tools obey the same list.
- The one extension allowed is agent-workspace's, `kodelet-extension-aw`, in the image and read-only: `aw-tool kodelet-extension`, which speaks Kodelet's extension protocol (JSON-RPC 2.0 over stdio, `Content-Length` framing) and registers `shell`, with a time limit of 21 minutes: a check held 10 minutes for a person, then a command of at most 10.
- A workspace's `kodelet-config.yaml` may narrow these and never widen them: Kodelet refuses a workspace setting that adds a tool or an extension to a list the runner set. Turning extensions off there takes the shell away.

### 4. What stays the same

The protocol, the record (`commands.checked`, the gateway's `tool.request`) and the refusal of `--sandbox none` are RFC 0027's. pi has no way to stop or provide a tool and is still refused the setting.

## Alternatives considered

- **Hooks only,** OpenCode's `tool.execute.before` and Kodelet's `tool.call`, as with Claude Code. Each fails open when its code is not there or does not answer (Motivation).
- **A shell run by the server,** reached through the gateway and run in the sandbox by agent-workspace. It would need a way into a running sandbox that agent-workspace does not have, and gains nothing over a tool in the sandbox whose absence means no shell.

## Security considerations

- **The check is applied inside the sandbox,** as Claude Code's is (ADR 0004); the sandbox stays the boundary, and the decision is made outside it by the service.
- **Ending the shell's process ends the shell,** not the check: Kodelet reports the tool as failed, and OpenCode's plugin code lives in its own process.
- **The tool runs what the service allowed,** with the folder and limits it was asked with. A command that runs a script runs whatever the script says when it runs.
- **OpenCode without the workspace's configuration** loses a project's own agents, commands and settings for a checked session; that is the price of keeping code the agent wrote out of OpenCode's process.

## Implementation status

Built on 2026-12-14: `aw-tool run-command` and `aw-tool kodelet-extension`; the OpenCode plugin in `images/opencode`, the Kodelet extension's entry in `images/kodelet` and `aw-kodelet`'s settings; the OpenCode settings in `internal/session`; OpenCode and Kodelet allowed with `agent.commands.check` in `internal/manifest`. Tested with a fake service, and on 2026-12-14 with OpenCode 1.18.34 and Kodelet 0.8.33-beta in the Docker sandbox, a scripted stand-in model and a real tool service: each was offered `shell` and no other shell (OpenCode no `bash`; Kodelet no `bash` or `code_execute`); a command the service allowed ran and its output was reported; `rm -rf /workspace/data` was refused with the service's reason, and a later `ls` found the folder still there.
