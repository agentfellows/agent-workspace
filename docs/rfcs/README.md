# RFCs

Designs for components and interfaces. Template: [0000-template.md](0000-template.md).

| # | Title | Component | Status |
|---|---|---|---|
| [0001](0001-session-manifest.md) | Session manifest | `internal/manifest` | Accepted · partially implemented (M0) |
| [0002](0002-event-ledger.md) | Event ledger | `internal/ledger` | Accepted · implemented for M0 |
| [0003](0003-model-gateway.md) | Model gateway | `internal/gateway` | Accepted · partially implemented (M0) |
| [0004](0004-platform-api-and-sdks.md) | Platform API, tenants and SDKs | `internal/controlplane`, `sdk/` | Draft · slice 1 implemented |
| [0005](0005-relay-and-joining.md) | Relay and joining: optional sharing of a session, off by default, from a browser first | `internal/relay`, `internal/shim`, `cmd/aw-shim`, `sdk/embed` | Accepted · built, but for SSH and the owner taking control |
| [0006](0006-sandbox-network-policy.md) | Sandbox network policy | `internal/sandbox`, `internal/edge` | Accepted · partially implemented |
| [0008](0008-headless-sessions.md) | Headless sessions | `internal/session`, `internal/manifest`, `cmd/aw` | Accepted · implemented for the local core |
| [0009](0009-persistent-workspaces.md) | Persistent workspaces | `internal/workspace`, `internal/session` | Accepted · implemented for the local core |
| [0010](0010-upstream-credentials.md) | Upstream credentials: API keys, cloud providers and subscriptions | `internal/gateway`, `cmd/aw` | Draft |
| [0011](0011-harness-settings.md) | Harness settings: the model, live output, quiet traffic | `internal/session`, `internal/gateway`, `internal/controlplane` | Accepted · implemented for Claude Code |
| [0012](0012-thin-harnesses.md) | OpenCode and pi as headless harnesses | `internal/session`, `images/` | Accepted · implemented |
| [0013](0013-tool-services.md) | Tool services through the gateway | `internal/gateway`, `internal/edge`, `images/shared` | Accepted · implemented; its simple protocol superseded by 0014 |
| [0014](0014-mcp-tool-services.md) | Tool services speak MCP, and aw-tool is an MCP client | `cmd/aw-tool`, `internal/session`, `images/` | Accepted · implemented |
| [0015](0015-idempotent-session-creation.md) | Idempotent session creation | `internal/controlplane`, `internal/ledger`, `sdk/go` | Accepted · implemented |
| [0016](0016-apple-container-sandbox.md) | A sandbox in Apple's containers | `internal/sandbox`, `images/`, `Makefile` | Accepted · implemented |
| [0017](0017-virtual-machine-sandbox.md) | A virtual machine of our own, with nothing else to install | `internal/sandbox`, `internal/edge`, `cmd/aw-vm`, `images/vm` | Accepted · not started |
| [0018](0018-session-inputs.md) | A session's inputs: files fetched by `aw` before the sandbox starts, checked, and mounted read-only at `/inputs` | `internal/manifest`, `internal/session`, `internal/sandbox` | Accepted · built |
| [0019](0019-talk-sessions.md) | Talk sessions: no sandbox and no harness, agent-workspace holds the conversation through the gateway | `internal/session`, `internal/manifest` | Accepted · built |
| [0020](0020-effort.md) | How hard the model thinks: `agent.effort`, which the gateway sets on every request to a model that accepts it | `internal/manifest`, `internal/gateway`, `internal/session` | Accepted · built |
| [0021](0021-kodelet-harness.md) | Kodelet as a headless harness, started by `aw-kodelet`, which points it at the gateway | `internal/session`, `internal/manifest`, `images/kodelet` | Accepted · built |
| [0022](0022-stable-tools.md) | Tools the provider can cache: the gateway writes every request's tool definitions with their keys in sorted order | `internal/gateway` | Accepted · built |
| [0023](0023-a-sessions-skills.md) | A session's skills: fetched before the sandbox starts, checked, and mounted read-only at `/skills`; Kodelet reads them from `~/.agents/skills` | `internal/manifest`, `internal/session`, `internal/sandbox` | Accepted · built |
| [0024](0024-sandbox-images.md) | Sandbox images: published for each release, or your own with the kit `aw` mounts read-only | `images/`, `internal/sandbox`, `internal/manifest` | Draft |
| [0025](0025-serving-over-tls.md) | Serving over TLS: `aw serve` with a certificate listens on any address, and the SDKs can trust a certificate authority of the caller's own | `cmd/aw`, `internal/controlplane`, `sdk/rust`, `sdk/go` | Accepted · built |
| [0026](0026-a-kernel-of-their-own-on-linux.md) | Sandboxes with a kernel of their own on Linux: the Docker provider runs each session's container under Kata or gVisor, checked at start and recorded | `internal/sandbox`, `cmd/aw` | Accepted · steps 1 and 2 built |
| [0027](0027-commands-checked-by-a-tool-service.md) | Commands checked by a tool service: `agent.commands.check` names a service asked before each shell command runs and told what it printed; Claude Code through managed hooks mounted read-only | `internal/manifest`, `internal/session`, `internal/sandbox`, `cmd/aw-tool` | Accepted |
| [0028](0028-a-checked-shell-for-opencode-and-kodelet.md) | A checked shell for OpenCode and Kodelet: their own shell turned off and `shell` given in its place, from a plugin and an extension, which asks the `agent.commands.check` service before each command | `cmd/aw-tool`, `internal/session`, `internal/manifest`, `images/opencode`, `images/kodelet` | Accepted |
| [0029](0029-built-in-tools-by-level.md) | Built-in tools by level: `agent.builtins` (`none`, `files`, `shell`) turned into each harness's own switches, with only the session's MCP services and no settings of the harness's own; Kodelet given the session's tools by its extension | `internal/manifest`, `internal/session`, `cmd/aw-tool`, `images/kodelet` | Accepted |
| [0030](0030-goose-harness.md) | goose as a headless harness: `aw-goose` writes its configuration in an empty folder, its own extensions off but for what `agent.builtins` allows, each tool service an MCP extension with the token from the environment | `internal/session`, `internal/manifest`, `cmd/aw-tool`, `images/goose` | Accepted · built |
| [0031](0031-subagents-and-long-tool-calls.md) | The harness's own subagents and long tool calls: `agent.subagents` turns Claude Code's `Agent`, OpenCode's `task` and goose's `summon` on or off at every level; Claude Code and OpenCode wait 5 minutes for a tool service | `internal/manifest`, `internal/session`, `cmd/aw-tool` | Accepted · built |
| [0032](0032-warm-sessions.md) | Warm sessions: a headless session with `warm` goes idle when its harness exits, its sandbox and files kept and nothing running; `POST /v1/sessions/{id}/turns` starts the harness again there under the turn's own manifest, budget, inputs, skills and tool tokens; ended by quiet, life, its owner, a session needing its workspace, or the service stopping | `internal/session`, `internal/sandbox`, `internal/gateway`, `internal/controlplane`, SDKs | Accepted · built |
| [0033](0033-running-in-the-cloud.md) | Running in the cloud: `aw serve` and its sandboxes together, one server with Docker today, then a virtual machine a session in the same private network; AWS Lambda MicroVMs tried first, Cloudflare Containers second | `internal/sandbox`, `internal/session`, `internal/edge`, `cmd/aw-shim`, `images/` | Draft |
| [0034](0034-shared-sessions-survive-a-restart.md) | Shared sessions survive a restart of `aw serve`: a service stop lets go of them and the next start picks them up, from a private note on disk; the budget is counted on the high side, the edge closes while `aw` is away, the clock runs on | `internal/session`, `internal/controlplane`, `internal/relay`, `internal/shim`, `internal/gateway`, `internal/edge`, `internal/sandbox` | Accepted · not built yet |

Upcoming:

- **0007 Timeline and summary** (M2): timeline model and summary contents.
