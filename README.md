# Agent Workspace

Hand someone an AI coding agent, under your rules.

Agent Workspace is open-source infrastructure for **delegated agent sessions**. You define a
workspace (a codebase, an agent such as Claude Code or Codex, a time limit, a budget, and
what it can reach), hand it to a person, and get back a complete record of what happened.
The person never sees your model API key, can't exceed the budget or the clock, and can't
reach anything you didn't allow.

```text
 your application ──API──► Agent Workspace ──► sandbox + agent ◄── participant (browser, terminal, ssh)
                                 │
                                 ├── gateway: your key stays here, every model call is metered and capped
                                 └── ledger:  every step recorded, for replay and review
```

## What it's for

Anything shaped like *"let this person use our AI agent, under our rules, and show us what
they did"*:

- technical assessments with identical tools for every participant
- courses and workshops where each student gets an agent with a budget
- controlled AI rollouts inside a company, without handing out API keys
- scoped, time-boxed access for contractors or outside experts
- product trials where prospects try an agent on a sample repository

Applications are built on the public API; nothing application-specific lives here
([ADR 0008](docs/decisions/0008-standalone-open-source-platform.md)).

## How it works

| Component | Job | Status |
|---|---|---|
| **Manifest** | Declarative description of a session: workspace, agents, budget, network, tools | Built |
| **Sandbox** | Isolated workspace per session; only the project folder is visible | Built (Docker; Apple containers on macOS 26, [RFC 0016](docs/rfcs/0016-apple-container-sandbox.md)) |
| **Edge** | The sandbox's only way out: forwards model calls to the gateway and lets through only the hosts the manifest allows | Built (Docker, Apple containers), [RFC 0006](docs/rfcs/0006-sandbox-network-policy.md) |
| **Gateway** | Proxy between agent and model provider: swaps in your key, meters usage, enforces budget and expiry | Built (Anthropic) |
| **Ledger** | Append-only record of everything that happened in a session | Built (SQLite, [ADR 0012](docs/decisions/0012-sqlite-store.md)) |
| **`aw` CLI + TUI** | Run a session locally, watch it live | Built |
| **Headless sessions** | Run with no terminal: a prompt in, the harness's output and an outcome out. Claude Code, OpenCode, pi or Kodelet | Built ([RFC 0008](docs/rfcs/0008-headless-sessions.md), [RFC 0012](docs/rfcs/0012-thin-harnesses.md), [RFC 0021](docs/rfcs/0021-kodelet-harness.md)) |
| **Persistent workspaces** | A named workspace keeps its files between sessions, one session at a time | Built ([RFC 0009](docs/rfcs/0009-persistent-workspaces.md)) |
| **Relay** | Streams the terminal to the participant and read-only observers | Planned (M1) |
| **Service API, Go and Rust SDKs** | `aw serve`: run headless sessions, follow their events, read output, revoke them | Built, one owner, loopback ([RFC 0004](docs/rfcs/0004-platform-api-and-sdks.md) slice 1). Rust SDK in `sdk/rust` |
| **Talk sessions** | No sandbox and no harness: agent-workspace holds the conversation through the gateway, for an agent that only talks and uses tools | Built ([RFC 0019](docs/rfcs/0019-talk-sessions.md)) |
| **Tool services** | The application's own tools, MCP servers called through the gateway, by the harness or the `aw-tool` command | Built ([RFC 0013](docs/rfcs/0013-tool-services.md), [RFC 0014](docs/rfcs/0014-mcp-tool-services.md)) |
| **Platform API, more SDKs, webhooks** | Templates, join tokens, usage, tenants | Planned (M1–M3) |

Every limit is enforced outside the agent, never by asking it nicely
([ADR 0004](docs/decisions/0004-enforce-boundaries-outside-the-harness.md)).

## Try it locally

Requirements: Go 1.23+, Docker or, on macOS 26 with Apple silicon, Apple's container tool (neither with `--sandbox=none`), an Anthropic API key.

```sh
make build                     # → bin/aw
make test
make image                     # sandbox image with Claude Code, and the edge image

export AW_UPSTREAM_API_KEY=sk-ant-...     # stays in the gateway; never enters the sandbox

./bin/aw manifest validate examples/manifests/hello.yaml
./bin/aw run -f examples/manifests/hello.yaml --sandbox=none   # quickest: no Docker, no isolation
./bin/aw run -f examples/manifests/hello.yaml                  # Docker sandbox

# on macOS 26 with Apple silicon, without Docker: Apple containers (RFC 0016)
brew install container && container system start
make image-apple                                               # the same images, in Apple's store
./bin/aw run -f examples/manifests/hello.yaml --sandbox=apple
./bin/aw watch <ID>            # in another terminal: timer, budget, live events

# headless: no terminal, a prompt in, a result out (RFC 0008)
./bin/aw run -f examples/manifests/headless.yaml --prompt "List the files here and describe them"
./bin/aw sessions
./bin/aw events <ID> | jq .
```

State lives in `~/.agent-workspace/sessions/<ID>/` (override with `AW_HOME`). A workspace
named in a manifest (`workspace.name`) is kept in `~/.agent-workspace/workspaces/<name>/` and
reused by later sessions; `aw workspaces` lists them.

Costs are worked out from a built-in price table. `aw prices` shows it, and rows in
`~/.agent-workspace/prices.toml` replace or add to it, for example to price a local model at
zero.

A session file:

```yaml
version: 1
name: debug-checkout-service
duration: 75m
workspace:
  repository: https://github.com/acme/checkout-service
  commit: 918af23
  setup: ["npm ci"]
agent:
  harnesses: [claude-code]
budget:
  tokens: 250000
  cost_usd: 5.00
network:
  egress: deny
  allow: [registry.npmjs.org]
git:
  push: false
```

## Repository layout

```text
cmd/aw/                 CLI entry point
internal/
  manifest/             session manifest schema + validation       (RFC 0001)
  ledger/               append-only event log                      (RFC 0002)
  gateway/              model proxy: key swap, metering, budgets   (RFC 0003)
  sandbox/              workspace isolation: docker, apple, none   (ADR 0005, RFC 0016)
  edge/                 the sandbox's only way out to the network  (RFC 0006)
  workspace/            workspaces that outlive a session          (RFC 0009)
  session/              lifecycle orchestration (M0 control plane)
  replay/               derive state from the ledger
  tui/                  Bubble Tea views
examples/manifests/     sample session files
images/claude-code/     sandbox image
docs/                   architecture, flows, ADRs, RFCs, milestones
```

## Documentation

- [Architecture](docs/architecture.md): components, lifecycle, trust model
- [Technical flows](docs/technical-flows.md): end to end, and how applications use it
- [Decisions](docs/decisions/) · [RFCs](docs/rfcs/) · [Milestones](docs/milestones/)

## Roadmap

| Milestone | Delivers | Status |
|---|---|---|
| [M0: Local](docs/milestones/m0-local.md) | manifest → sandbox → gateway → ledger → `aw watch`, on one machine | 🟡 core done; manual Docker run pending |
| [M1: Delegation](docs/milestones/m1-delegation.md) | remote join, live observing, revoke, egress and model/MCP enforcement, second provider | ⚪ |
| [M2: Evidence](docs/milestones/m2-evidence.md) | timelines and summaries, sandbox activity capture, tamper-evident ledger | ⚪ |
| [M3: Public API and SDKs](docs/milestones/m3-public-api.md) | tenants, templates, server and embed SDKs, webhooks, metering | ⚪ |

## Status

Early. The local core runs and is covered by unit and end-to-end tests; it hasn't yet been
exercised with a real agent against the live API. APIs will change before 1.0.

## License

[Apache License 2.0](LICENSE), provisionally. The license will be confirmed before the
repository is made public.
