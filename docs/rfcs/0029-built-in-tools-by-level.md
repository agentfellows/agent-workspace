# RFC 0029: Built-in tools by level

- **Status:** Accepted · built
- **Created:** 2026-12-14
- **Component:** `internal/manifest`, `internal/session`, `cmd/aw-tool`
- **Related:** [RFC 0027](0027-commands-checked-by-a-tool-service.md) (commands checked by a tool service), [RFC 0028](0028-a-checked-shell-for-opencode.md) (a checked shell for OpenCode), [RFC 0013](0013-tool-services.md) (tool services), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md)

## Summary

`agent.builtins` sets what a harness's own tools may do: `none` (the session's tool services only), `files` (also read and write files) or `shell` (also run commands). agent-workspace turns it into each harness's own switches. Set to any level, the harness also loads only the session's MCP services and no settings file of its own. Empty, the harness keeps its defaults, as before.

## Motivation

An application that gives an agent only its own tools has had no way to say so: every harness starts with a shell, a web fetch and whatever settings and MCP servers it finds in the workspace or the user's folder. RFC 0027 and RFC 0028 check the shell's commands; they do not take the shell away from an agent that needs none.

## Design

### 1. The manifest

```yaml
agent:
  harnesses: [claude-code]
  builtins: files
```

| Level | The harness may |
|---|---|
| `none` | call the session's tool services, and read the skills it is given |
| `files` | also read and write files in its workspace |
| `shell` | also run commands, checked when `agent.commands.check` is set |

Checked when the manifest is read: an unknown level; `none` or `files` with pi, which reaches its tools through its shell; `none` or `files` with `agent.commands.check`, which would have no shell to check.

### 2. Claude Code

Any level adds `--strict-mcp-config`, so only the session's services in `--mcp-config` load, and `--setting-sources ""`, so no user, project or local settings file is read. The managed settings that hold RFC 0027's hooks are not a setting source and still apply. `none` and `files` add `--tools`:

- `none`: `Skill`
- `files`: `Read,Write,Edit,Glob,Grep,NotebookEdit,TodoWrite,Skill`

`shell` keeps Claude Code's default set. Tried with Claude Code 2.1.346: the model is offered exactly these, plus MCP tools and its tool search.

### 3. OpenCode

The session's configuration denies, for every agent:

- `none`: `read`, `edit`, `glob`, `grep`, `list`, `bash`, `task`, `webfetch`, `websearch`, `lsp`
- `files`: `bash`, `webfetch`, `websearch`

With a check, `bash` is denied as in RFC 0028. Any level sets `OPENCODE_DISABLE_PROJECT_CONFIG`, so no `opencode.json` or `.opencode` folder in the workspace adds a tool, plugin or MCP server. The configuration is written whole, so its only MCP servers are the session's.

### 4. pi

pi takes only `shell`, the level it has.

## Tried

The scripts and every run's output are in [`bench/builtins`](../../bench/builtins/README.md).

On 2026-12-14 in Docker, with a stand-in model that logs the tools it is offered and one service with one tool, `greet`:

| Harness | `none` | `files` | `shell` | `shell` with a check |
|---|---|---|---|---|
| Claude Code 2.1.346 | `Skill` | `Read`, `Write`, `Edit`, `Glob`, `Grep`, `NotebookEdit`, `Skill` | its defaults, `Bash` among them | its defaults, `Bash` checked by hooks |
| OpenCode 1.18.34 | `desk_greet`, `skill`, `todowrite` | also `read`, `write`, `edit`, `glob`, `grep`, `task` | also `bash`, `webfetch` | `shell` in place of `bash` |

Claude Code's MCP tools did not reach the model in that run, at any level or with none set: it expands `${ANTHROPIC_API_KEY}` in an MCP header to nothing. That is fixed apart from this RFC, by giving the header the token as `AW_SESSION_TOKEN`; with it, `mcp__desk__greet` is offered at `none`.

## Not in this RFC

- Mapping `agent.permissions` patterns for OpenCode.
- A harness's own memory feature.
