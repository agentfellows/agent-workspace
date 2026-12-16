# RFC 0031: The harness's own subagents, and long tool calls

- **Status:** Accepted · built
- **Created:** 2026-12-16
- **Component:** `internal/manifest`, `internal/session`, `cmd/aw-tool`
- **Related:** [RFC 0029](0029-built-in-tools-by-level.md) (built-in tools by level), [RFC 0030](0030-goose-harness.md) (goose)

## Summary

`agent.subagents` turns the harness's own subagent tool on (`harness`) or off (`off`) at every level; left out, the level decides as before. Claude Code and OpenCode are told to wait 5 minutes for a tool service's answer, which is what `aw-tool` already gives one call. An application whose service holds a call for a while, such as one that waits for work it started, can count on 5 minutes on every harness.

## Motivation

An application may run subagents of its own and want the harness's off, so that every subagent is a session it sees and limits. Another may want the harness's subagents whatever the level. Today the level decides alone:

| Harness | Subagent tool | On at |
|---|---|---|
| Claude Code 2.1.346 | `Agent` (formerly `Task`), and `Workflow`, which runs several | `shell` |
| OpenCode 1.18.34 | `task` | `files`, `shell` |
| goose 1.63.0 | the `summon` extension | `shell` with no check |
| Kodelet | its subagent tool | never: `allowed_tools` leaves it out |
| pi | none | |

A tool call to a session's tool service is cut off well before a service may need: Claude Code and OpenCode give it 60 seconds.

## Design

### 1. The manifest

```yaml
agent:
  harnesses: [opencode]
  builtins: files
  subagents: off
```

`harness` is refused for pi and Kodelet, which have no subagent tool that can be kept to the level. Any other value than `harness` or `off` is refused.

### 2. Each harness

| Harness | `harness` | `off` |
|---|---|---|
| Claude Code | `Agent` added to `--tools` at `none` and `files`; its defaults at `shell` have it | `--disallowedTools Agent,Task,Workflow` |
| OpenCode | `task` no longer denied at `none` | `task` denied at every level |
| goose | `summon` on | `summon` off |

A subagent of the harness's own inherits its parent's tools, so `harness` gives it the level's and no more. With a check, its commands are checked as its parent's are.

### 3. Long tool calls

| Harness | Waits for one tool call |
|---|---|
| Claude Code | `MCP_TOOL_TIMEOUT`, now set to 5 minutes; 60 seconds unless set |
| OpenCode | each MCP entry's `timeout`, now 5 minutes; 60 seconds unless set, and at most 5 minutes whatever is set |
| goose | 21 minutes, set by `aw-goose` (RFC 0030) |
| pi, Kodelet | `aw-tool`'s 5 minutes (`callTimeout`) |

## How it was checked

The scripts and every run's output are in [`bench/long-calls`](../../bench/long-calls/README.md).

On 2026-12-16, each harness's image in Docker, through `aw run`, with a stand-in model that calls a session tool whose service answers after a set time:

| Harness | Answer after 5½ minutes | After 4¾ minutes |
|---|---|---|
| goose | received | |
| pi | received | |
| Kodelet, `builtins: none` | received | |
| OpenCode, before | cut off at 60 s | |
| OpenCode, `timeout` set | cut off at 5 min | received |
| Claude Code, before | cut off at 60 s | |
| Claude Code, `MCP_TOOL_TIMEOUT` set | | received |

With `builtins: files` and `subagents: off`, Claude Code was offered `Edit`, `Glob`, `Grep`, `NotebookEdit`, `Read`, `Skill`, `Write` and the session's tool, and OpenCode `edit`, `glob`, `grep`, `read`, `skill`, `todowrite`, `write` and the session's tool: neither offered its subagent tool.

Kodelet with no level reaches the tools through its `bash` tool, which takes at most 120 seconds; with any level they are its own tools, through `aw-tool`.

## Not in this RFC

Calls longer than 5 minutes: OpenCode ends them whatever it is told. A service that needs longer answers at once and delivers the result another way.
