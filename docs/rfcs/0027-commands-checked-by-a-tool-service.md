# RFC 0027: Commands checked by a tool service

- **Status:** Accepted · built
- **Created:** 2026-12-14
- **Component:** `internal/manifest`, `internal/session`, `internal/sandbox`, `cmd/aw-tool`, `images/claude-code`
- **Related:** [RFC 0013](0013-tool-services.md) (tool services), [RFC 0014](0014-mcp-tool-services.md) (MCP tool services, `aw-tool`), [RFC 0023](0023-a-sessions-skills.md) (read-only mounts), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md)

## Summary

A manifest may name a tool service that checks each command the harness's shell is about to run: `agent.commands.check: <service>`. Before the shell runs a command, the harness asks the service, through the session's gateway, and runs the command only when the service answers `run`; otherwise the agent reads the service's reason. After a command runs, the harness tells the service what it printed. Claude Code does this with hooks that agent-workspace sets in its managed settings, mounted read-only, which no setting in the workspace can turn off. A harness without such hooks is refused the setting.

## Motivation

An application that hands an agent a shell wants to decide which commands run: let reading and building run, have deleting a folder or pushing wait for a person, refuse some outright, and keep a record of each. Permissions (`agent.permissions.allow` and `deny`) are patterns fixed when the session starts, in the harness's own syntax, and nothing outside the sandbox hears of a command. An application deciding each command needs the command, at the moment it is about to run, and a way to say no.

## Design

### 1. The manifest

```yaml
agent:
  harnesses: [claude-code]
  commands:
    check: project   # a tool service named in tools.services
```

`agent.commands.check` names one of the manifest's tool services. Validation refuses a name that is not one, and a harness in `harnesses` that cannot check commands (section 4).

### 2. The protocol

The service is asked with two JSON-RPC methods, sent to its MCP address through the gateway as a tool call is, with the session's token. Neither is a tool: the service does not list them, and the harness's model is never offered them.

- **`agent-workspace/check_command`,** params `{command, cwd, scripts}`: the command line as the shell will read it, the folder it runs in, and the files it names. `scripts`, added on 2026-12-14 and left out when there are none, lists `{path, text}` for each word of the command that is a regular text file in `/workspace`, after following links: at most 8 files and 64 KB in all, binary and oversized files left out. A service's judge reads them, as `run.py` in `python3 run.py`; the text is what the file held when the hook read it. The result is `{decision, reason}`. `decision` is `run` for a command that may run; any other value refuses it, and `reason` is what the agent reads. A service that holds a command for a person answers when the person has decided.
- **`agent-workspace/command_ran`,** params `{command, cwd, output, failed}`: after a checked command ran, its output, at most 16 KB, and whether it failed. The result is ignored.

A check that fails, because the service cannot be reached, answers an error or takes longer than the hook's time limit, refuses the command, with the reason.

### 3. Claude Code

When `agent.commands.check` is set, the session writes Claude Code's managed settings into a folder of its own and the sandbox mounts it read-only at `/etc/claude-code`, where Claude Code reads managed settings on Linux:

```json
{
  "allowManagedHooksOnly": true,
  "disableAllHooks": false,
  "hooks": {
    "PreToolUse":        [{ "matcher": "Bash", "hooks": [{ "type": "command", "command": "aw-tool check-command project", "timeout": 660 }] }],
    "PostToolUse":       [{ "matcher": "Bash", "hooks": [{ "type": "command", "command": "aw-tool command-ran project" }] }],
    "PostToolUseFailure":[{ "matcher": "Bash", "hooks": [{ "type": "command", "command": "aw-tool command-ran project" }] }]
  }
}
```

- **`aw-tool check-command <service>`** reads the hook's input on stdin, asks `check_command`, and prints Claude Code's answer: `permissionDecision` `allow` for `run`, `deny` with the reason otherwise. A `deny` stops the command in every permission mode, `full` included.
- **`aw-tool command-ran <service>`** reads the hook's input, sends `command_ran`, and always exits 0.
- **Managed settings** come before every other source, the workspace's `.claude/settings.json` included, which the agent can write and which outlives the session in a named workspace. `allowManagedHooksOnly` keeps hooks from any other source from running, so no hook the agent writes runs a command unchecked; `disableAllHooks` set anywhere else cannot turn managed hooks off.
- **The time limit,** 11 minutes, lets a service hold a command for a person for 10.

### 4. Other harnesses and sandboxes

- **OpenCode and Kodelet** are given a shell of agent-workspace's in place of their own, which asks the service before each command ([RFC 0028](0028-a-checked-shell-for-opencode-and-kodelet.md)). **pi** has no way to do this checked here yet: a manifest naming it with `agent.commands.check` is refused at validation, saying so.
- **A sandbox that does not isolate the filesystem** (`--sandbox none`) cannot keep the managed settings out of the agent's reach: the session is refused, as `permissions.mode: full` is.

### 5. The record

The gateway already records each tool request (`tool.request`), so each check and each report is in the session's ledger, with its size and status. The session records `commands.checked` with the service's name when it starts.

## Alternatives considered

- **A shell of agent-workspace's own,** run outside the harness, with the harness's shell turned off. It would be enforced outside the harness, as ADR 0004 asks, but needs a call into the sandbox to run each command, loses the folder and settings a shell keeps between commands, and changes how commands behave for the harness's users. It stays the way for a harness with no hook.
- **`--settings` on the command line,** in place of managed settings. A project's `.claude/settings.json` could still add hooks of its own, and whether it could turn the command line's off is not documented.

## Security considerations

- **The check is applied inside the harness,** as permissions are (ADR 0004): it shapes what the harness does, and the sandbox stays the boundary. A command that runs a script runs whatever the script says.
- **The decision is made outside the sandbox,** by the service, which sees every command before it runs and can refuse it; the agent cannot change the managed settings, the hook or `aw-tool`, all read-only.
- **A check that fails refuses the command.**

## Decided

Accepted on 2026-12-14, each question as recommended:

1. **Output is reported** to the service, at most 16 KB.
2. **Other harnesses are refused** the setting, as a check that silently does nothing is worse than none.

## Implementation status

Built: `agent.commands.check` in `internal/manifest`; the managed settings written per session in `internal/session/commands.go` and mounted read-only at `/etc/claude-code` by the Docker and Apple providers; `aw-tool check-command` and `aw-tool command-ran` in `cmd/aw-tool/commands.go`, which deny a command whenever the check cannot be made; `commands.checked` in the ledger. Tested with a fake service and the `none` sandbox's refusal, and on 2026-12-14 with Claude Code 2.1.346 in the Docker sandbox, a scripted stand-in model and a real tool service: a command the service allowed ran and its output was reported; `rm -rf /workspace/data` was denied with the service's reason, and a later `ls` found the folder still there; a run that wrote `{"disableAllHooks": true}` to the workspace's `.claude/settings.json` and `settings.local.json` was still denied.
