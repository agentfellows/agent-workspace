# RFC 0030: goose as a headless harness

- **Status:** Accepted · built (2026-12-16)
- **Created:** 2026-12-16
- **Component:** `internal/session`, `internal/manifest`, `cmd/aw-tool`, `images/goose`, `Makefile`
- **Related:** [RFC 0021](0021-kodelet-harness.md) (Kodelet), [RFC 0012](0012-thin-harnesses.md) (OpenCode and pi), [RFC 0014](0014-mcp-tool-services.md) (tool services), [RFC 0023](0023-a-sessions-skills.md) (skills), [RFC 0028](0028-a-checked-shell-for-opencode-and-kodelet.md) (a checked shell), [RFC 0029](0029-built-in-tools-by-level.md) (built-in tools by level), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md)

## Summary

[goose](https://github.com/block/goose) (Apache 2.0, one Rust program) runs headless as `goose run`. Like Kodelet, it is started by a small script in its image, `aw-goose`, which writes goose's configuration for the session into an empty folder: the Anthropic Messages API on the session's gateway, every extension of goose's own off unless the session's level allows it, and each of the session's tool services as an MCP extension of its own. goose speaks MCP itself, so a model sees the application's tools as tools, with no shell command between.

## Motivation

An application that runs agents on local models wants a harness made for them. goose is one: it speaks MCP natively, runs on any model behind the Anthropic or OpenAI APIs, and is written in Rust, so it is one file in its image. Of the harnesses agent-workspace runs, OpenCode and Claude Code also speak MCP, but bring a coding agent's prompt and tools; pi reaches tools only through its shell; Kodelet through agent-workspace's extension.

Tried outside agent-workspace on 2026-12-16, on a small local model (qwen3.5:9b through Ollama's Anthropic-compatible API), with the same five support-desk tools as an MCP server and nothing else, goose 1.63.0 and OpenCode 1.18.34 each ran five tasks twice. Both called every tool right; goose finished all ten with an answer, on less than half OpenCode's prompt ([How it was checked](#how-it-was-checked)).

## Design

```yaml
agent:
  harnesses: [goose]
  model: claude-sonnet-4-6   # required, as for pi, OpenCode and Kodelet
```

### 1. Launch

`aw-goose` makes `GOOSE_PATH_ROOT` a new, empty folder in the session's home, writes `config/config.yaml` there, and runs:

```sh
goose run --no-session --output-format stream-json -i -
```

with the prompt on stdin, never in argv. `--no-session` keeps no conversation file. Its settings: the session token and the last three in its environment, the rest in the file:

| Variable | Value | Why |
|---|---|---|
| `GOOSE_PROVIDER`, `GOOSE_MODEL` | `anthropic`, `AW_MODEL` | The Messages API, as every harness here speaks it |
| `ANTHROPIC_HOST` | the gateway's address | goose's name for the base address |
| `ANTHROPIC_API_KEY` | the session token | Read from the environment: the file holds no secret |
| `GOOSE_MODE` | `auto` | It never asks; nobody is there to answer |
| `GOOSE_TELEMETRY_ENABLED` | `false` | No usage data sent |
| `GOOSE_DISABLE_KEYRING` | `1` | No keyring in a sandbox |
| `GOOSE_DISABLE_SESSION_NAMING` | `true` | No background model call to name the session |
| `CONTEXT_FILE_NAMES` | `["AGENTS.md"]` | The workspace's `AGENTS.md` is read, as OpenCode reads it; `.goosehints` is not |

`goose run` never asks for approval, so goose is in `neverAsks` and runs only in a sandbox that isolates the filesystem, as pi and Kodelet do.

### 2. Only the extensions the level allows

goose turns on several extensions of its own unless its configuration turns them off by name: in 1.63.0 the developer tools (`shell`, `write`, `edit`, `tree`, `read_image`), an extension manager that installs other extensions, apps, a scheduler, subagents (`summon`), code analysis and "top of mind". With them on, a session offered the model 22 tools for five of the application's, and its prompt was more than three times as long. `aw-goose` therefore lists every one of goose's own extensions, each `enabled: false`, and turns on only what the level allows (RFC 0029):

| Level | goose is given |
|---|---|
| `none` | the session's tool services |
| `files` | also `developer` with `available_tools: [write, edit, tree]`, and agent-workspace's `read` |
| `shell` | also all of `developer` |
| `shell` with `agent.commands.check` | `developer` with `[write, edit, tree]`, and agent-workspace's `read` and checked `shell` in place of goose's |
| empty, commands not checked | goose's defaults, as with the other harnesses |

With commands checked every extension of goose's own is off whatever the level, not only its shell: the extension manager could otherwise install a stdio extension that runs commands unchecked.

goose's developer extension has no tool that reads a file: it reads through its shell. At `files`, and when the shell is checked, agent-workspace provides `read` (a text file in `/workspace`, `/inputs` or `/skills`, links followed and checked, cut to its first 256 KB) from the same program as the checked shell.

The list of goose's own extensions is checked against the pinned version when the image is built: a test starts the image at each level with a stand-in model that records the tools each request offers, and compares them with the expected list. A new goose release that adds an extension on by default fails that test before it reaches a session.

`load_skill` is always offered: it belongs to goose's skills, not to an extension. It reads the skills the session gives (section 4) and goose's own, which are its documentation.

### 3. The session's tool services

Each service is one `streamable_http` extension:

```yaml
extensions:
  project:
    type: streamable_http
    name: project
    uri: http://edge:8080/tools/project/mcp
    headers:
      Authorization: "Bearer $AW_SESSION_TOKEN"
    env_keys: [AW_SESSION_TOKEN]
    timeout: 1260
    enabled: true
```

goose fills `$AW_SESSION_TOKEN` from the environment when it connects, so the token is not written to the file. Tool names reach the model as `<service>__<tool>`. The time limit is RFC 0028's 21 minutes: a call held ten minutes for a person, then up to ten of work.

### 4. Skills

`aw-goose` links `~/.agents/skills` to `/skills`, as `aw-kodelet` does (RFC 0023): goose reads its user's skills there. It also reads `.agents/skills` in the workspace, the agent's own files; those are instructions, as `AGENTS.md` is, and change no setting.

### 5. The checked shell

When `agent.commands.check` is set, agent-workspace's tools are a stdio MCP extension, `aw-tool goose-extension <service>`, from the image and read-only. It offers `shell` (one argument, `command`), which runs through `aw-tool run-command` exactly as RFC 0028's tools do, and `read`. If the extension does not start, goose runs without it: the session then has no shell at all, since goose's own is off. A failure takes the shell away, never the check.

### 6. Output

goose's `stream-json` is one JSON object a line: `message` events (an assistant's `text`, `thinking` and `toolRequest` parts, the user's `toolResponse`), and a last `complete` event with the token counts. agent-workspace records it as the harness's output for the `json` and `stream-json` formats; for `text` it runs goose with `--output-format text --quiet`, which prints only the answer.

### 7. Image

`images/goose` is Debian slim with goose's static (musl) Linux build, the version pinned and each architecture's SHA-256 written in the Dockerfile, since the release publishes no checksums; then `aw-goose` and `aw-tool`, and the same unprivileged user as the other images. goose's binary is about 200 MB.

## Alternatives considered

- **goose's own permission rules** (`never_allow` per tool) in place of turning extensions off. They refuse a call after the model has chosen it; a tool that is not offered costs no prompt and cannot be chosen.
- **Kodelet's way, the tools through an extension of agent-workspace's.** goose speaks MCP to a service over HTTP itself, so nothing is needed between.
- **The ACP server goose also ships** (`goose-acp`). It suits an editor driving goose; a headless session needs only `goose run`.

## How it was checked

The scripts and every run's output are in [`bench/goose`](../../bench/goose/README.md).

The trial behind this RFC, on 2026-12-16, outside agent-workspace: each harness in a container, qwen3.5:9b through Ollama's Anthropic-compatible API, the five tools of a support desk as one MCP server, and none of the harness's own tools (OpenCode with RFC 0029's `none` denials, goose with every extension of its own off). Five tasks (opening hours, open billing tickets, one ticket's customer, a reply quoting a help article, a reply to the oldest open ticket), each run twice, checked from the server's record of calls and the answer.

| | goose 1.63.0 | OpenCode 1.18.34 |
|---|---|---|
| Tasks done | 10 of 10 | 9 of 10 |
| Tool calls refused or wrong | 0 of 17 | 0 of 17 |
| Runs that ended with no answer | 0 | 4 (one of them the task it failed) |
| Time per task, median | 72 s | 80 s |
| Input tokens a run, median, as each reports them | about 4,000 | about 9,000 |
| Output tokens, all ten runs | 2,941 | 1,696 |

OpenCode's failure fetched the ticket and then ended with nothing said. The difference in tasks done is one run of ten, which may be chance; what holds is that both called every tool right, and that goose's prompt is the smaller. A first run with goose's own extensions left on offered the model 22 tools and took about 13,000 input tokens a run, which is why section 2 turns them off.

Checked the same day: goose fills `$AW_SESSION_TOKEN` in an extension's header from the environment when listed in `env_keys`, and the token is not in its configuration file.

Built on 2026-12-16 with goose 1.63.0, in the Docker sandbox, through the gateway with the session token, on qwen3.5:9b through Ollama:

- At `none`, a session called the desk's tool and answered. The tools goose offered at each level were the table's in section 2: at `none` the service's tools and `load_skill`; at `files` also `write`, `edit`, `tree` and `workspace__read`; at `shell` goose's developer tools; with commands checked `workspace__shell` in place of goose's `shell`.
- With commands checked, the service allowed `echo hello > note.txt && cat note.txt`, which printed `hello`, and refused `rm note.txt`, whose reason goose was given.
- No session raised `network.blocked` or `policy.unenforced`.
- `TestGooseImageTools` starts the image at each level with a stand-in model that records the tools offered, and runs in CI.

Found while building it:

- **The sandbox's `/tmp` is not writable,** and goose's developer extension panicked making a folder there. `aw-goose` points `TMPDIR` into goose's own folder.
- **goose opens an MCP connection with `server/discover`,** a method from a newer draft of MCP, and when the server answers that it has no such method, lists the tools without initializing. A tool service that keeps sessions and refuses requests before `initialize` gives goose no tools. A service should answer `tools/list` without a session, as the services in agent-workspace's examples do.
- The Apple container sandbox is not tried yet.

## Open

- goose's version is pinned in the Dockerfile; each new release is checked by the extension test before it is taken.
- goose reads project settings from the workspace in places this RFC has not found; any found are turned off as RFC 0029 turns off OpenCode's.
- goose's lead and worker models (a large model plans, a small one acts) could take `AW_SMALL_MODEL`. Not used yet.
