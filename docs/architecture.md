# Architecture

Status: living document · Last updated: 2026-12-25

## 1. What we're building

Agent Workspace is open-source infrastructure for **delegated agent sessions**: an *owner*
provisions an ephemeral, budgeted, policy-bound workspace with an AI coding-agent *harness*
(Claude Code, OpenCode, goose, …) and hands it to a *participant*. The owner watches live,
replays afterwards, and the session expires or is revoked.

Applications (an assessment tool, a training platform, a contractor-access portal) are
built on top through the public API. Nothing in the core knows about any application's
domain; see [ADR 0008](decisions/0008-standalone-open-source-platform.md).

### Vocabulary

| Term | Meaning |
|---|---|
| **Owner** | Creates sessions and pays for model usage. Holds the upstream credential. |
| **Participant** | Uses the session. Never holds a credential of the owner's. |
| **Observer** | Watches a session read-only (usually the owner). |
| **Harness** | The agent program the participant drives (e.g. `claude`). Treated as **untrusted**. |
| **Manifest** | Declarative description of one session ([RFC 0001](rfcs/0001-session-manifest.md)). |
| **Ledger** | Append-only event log per session ([RFC 0002](rfcs/0002-event-ledger.md)). |
| **Gateway** | The proxy every model call passes through. It holds the owner's key, counts usage, and refuses calls over a limit ([RFC 0003](rfcs/0003-model-gateway.md)). |
| **Edge** | The proxy every other connection from the sandbox passes through. It lets through only the hosts the manifest allows ([RFC 0006](rfcs/0006-sandbox-network-policy.md)). |
| **Session token** | Random per-session secret the harness presents to the gateway instead of an API key. |

## 2. Components

```text
  owner ── aw CLI ──►  ┌──────────────────────────────────────┐
  (a terminal, or a    │            control plane             │  internal/session
   prompt for a        │ manifest → workspace, tokens,        │  (in-process today)
   headless session)   │ gateway, sandbox + edge, lifecycle   │
                       └───┬───────────────┬──────────────┬───┘
               takes and   │    provisions │              │ starts
               returns     ▼               ▼              ▼
        ┌────────────────────┐  ┌─────────────────────┐  ┌──────────────────┐
        │  workspace store   │  │ session network     │  │     gateway      │ internal/gateway
        │ named workspaces   │  │ (no route out)      │  │ edge secret,     │
        │ that outlive a     │  │                     │  │ session token,   │
        │ session            │  │  ┌───────────────┐  │  │ budget, expiry,  │──► model provider
        └─────────┬──────────┘  │  │    sandbox    │  │  │ key swap,        │
  internal/workspace │          │  │ /workspace +  │  │  │ metering, prices │
                  │  mounted    │  │ harness       │  │  └────────▲─────────┘
                  └────────────►│  └──────┬────────┘  │           │ model calls
                                │         │ all       │           │ + network events
                                │         ▼ traffic   │           │
                                │  ┌───────────────┐  │           │
                                │  │     edge      │──┼───────────┘
                                │  │ model door,   │──┼──────────► allow-listed hosts
                                │  │ allow-list    │  │
                                │  └───────────────┘  │  internal/edge
                                └─────────────────────┘  internal/sandbox
                                           │
                 control plane, gateway and edge all write to
                                           ▼
                            ┌─────────────────────────────────┐
                            │   ledger (SQLite, all sessions) │  internal/ledger
                            └───────────────┬─────────────────┘
                                            ▼
                            ┌─────────────────────────────────┐
                            │ replay (fold → state)           │  internal/replay
                            │              → tui watch        │  internal/tui
                            └─────────────────────────────────┘
```

Pages with pictures for each part:

| Part | Page |
|---|---|
| The sandbox's network and the edge | [How the edge works](edge.md) |
| Workspaces that outlive a session | [Workspace lifecycle](workspace-lifecycle.md) |
| Sessions with no terminal | [How a headless session works](headless-sessions.md) |
| Turning tokens into dollars, and budgets | [How pricing works](pricing.md) |
| Applications driving sessions over HTTP | [How the service API works](service-api.md) |
| An agent calling the application's own tools | [How aw-tool works](aw-tool.md) |

| Package | Responsibility | Depends on | Must not know about |
|---|---|---|---|
| `internal/manifest` | Schema, defaults, validation | — | runtime |
| `internal/ledger` | Ordered, durable, append-only events | — | event meaning |
| `internal/gateway` | Credential swap, usage metering, budget and expiry enforcement | ledger | filesystems, UI, harness type |
| `internal/workspace` | Workspaces that outlive a session: one holder at a time, names that cannot be paths | — | sessions, sandboxes |
| `internal/edge` | The sandbox's only way out: model forwarder and allow-list proxy | manifest (rules), gateway (wire names) | provider keys, budgets |
| `internal/archive` | A folder packed and unpacked, trusting nothing in it | — | sessions, sandboxes |
| `internal/remote` | The link to a sandbox on another machine: files and commands, both ends | archive | sessions, clouds, models |
| `internal/sandbox` | Provision/exec/destroy an isolated workspace and its network; declare what it enforces | — | models, billing |
| `internal/session` | Lifecycle orchestration (M0 control plane) | all of the above | how events are rendered |
| `internal/controlplane` | The service API (`aw serve`): sessions over HTTP | session, ledger, replay, `sdk/go` types | how sessions are isolated |
| `internal/fleet` | The fleet's server ([RFC 0035](rfcs/0035-a-fleet-of-workers.md)); and a worker's connection to it: joining, the line, where each session runs, the record in Postgres | record, ledger, manifest, `sdk/go` | how sessions are run or isolated |
| `internal/apihttp` | Reading and answering API requests, and who may make which | `sdk/go` types, `internal/apps` | what is asked |
| `internal/apps` | The applications that share a service, and their keys | `sdk/go` types | how they are stored |
| `internal/apigen` | Write `docs/openapi.json` and the TypeScript and Python types from the Go ones (`make api`) | `sdk/go` source, `internal/apihttp` | how the service works |
| `internal/record` | Answer the API's questions about a session from its record | ledger, replay, `sdk/go` types | where the record is kept |
| `internal/replay` | Derive a session's state from events | ledger (+ payload types) | how events were produced |
| `internal/telemetry` | Send events to an OpenTelemetry collector, as spans | ledger (+ payload types) | how events were produced |
| `internal/tui` | Terminal views | replay, ledger | sandbox, gateway internals |
| `cmd/aw` | CLI wiring | everything | — |

Dependency rule: arrows only point *down* this table. `ledger` and `manifest` are leaves;
`gateway` and `sandbox` never import each other.

## 3. Session lifecycle

```text
aw run -f m.yaml [--prompt "..."]
  │
  ├─ load + validate manifest                     (error → exit, nothing created)
  ├─ new session id, ~/.agent-workspace/sessions/<id>/  ─► session.created {mode, workspace}
  ├─ workspace: take the named one (locked)       ─► workspace.attached
  │             or make a fresh one for this session (git clone + checkout)
  ├─ listen for gateway on host
  ├─ sandbox.Create: session network, edge, then the sandbox on that network
  │     sandbox env: ANTHROPIC_BASE_URL=http://edge:8080, ANTHROPIC_API_KEY=<session token>,
  │                  HTTPS_PROXY=http://edge:3128
  ├─ report policies the sandbox can't enforce   ─► policy.unenforced (one per gap)
  ├─ run manifest setup commands                 ─► sandbox.ready
  ├─ clock starts; gateway starts serving        ─► session.started {expires_at}
  ├─ exec harness: attached to the owner's terminal, or headless with the prompt on stdin
  │                                              ─► harness.started {mode, argv, permissions}
  │     ↳ every model call:  model.request → budget.consumed [→ budget.exhausted]
  │     ↳ upstream refused or unreachable: model.failed {model, status, message}
  │     ↳ agent hangs up early: still charged, by the provider's count or a guess
  │     ↳ after budget/expiry: gateway.rejected
  │     ↳ other traffic, through the edge:  network.allowed / network.blocked
  │     ↳ at expires_at:     session.expired, sandbox destroyed (kills the harness)
  ├─ harness exits                               ─► harness.exited {code}
  ├─ sandbox, edge and session network removed   ─► sandbox.removed   (unless --keep)
  ├─ gateway finishes metering                   ─► session.ended {totals, outcome}
  └─ named workspace handed back                 ─► workspace.released
```

## 4. Trust model

The design assumes **the harness is hostile**. It may be prompt-injected, misconfigured, or
driven by a participant trying to exceed the rules. See
[ADR 0004](decisions/0004-enforce-boundaries-outside-the-harness.md).

| Asset | Protection | Status |
|---|---|---|
| Owner's model credential | Lives only in the gateway process; harness gets a session token that only the gateway accepts | ✅ enforced |
| Spend | Gateway meters every `/v1/messages` response and rejects new requests once a budget is hit | ✅ enforced (in-flight requests may overshoot) |
| Time | Gateway rejects after `expires_at`; control plane destroys sandbox | ✅ enforced |
| Host filesystem | Container sees only `/workspace`, and the session's inputs and skills, read-only | ✅ docker, apple, lambda · ❌ `--sandbox=none` |
| Network egress | Sandbox on an internal network; a per-session edge is the only route out, to the gateway and to allow-listed hosts ([RFC 0006](rfcs/0006-sandbox-network-policy.md)) | ✅ docker, apple, lambda · ❌ `--sandbox=none` |
| Model choice | With `agent.model` set, the gateway refuses any other model ([RFC 0011](rfcs/0011-harness-settings.md)) | ✅ enforced |
| Tools of a service (`tools.services`) | The agent reaches only the services listed, through the gateway, and only the tools named for each, when they are named ([RFC 0013](rfcs/0013-tool-services.md#naming-the-tools)) | ✅ enforced |
| Integrity of evidence | Ledger written only by trusted components, never by the harness | ✅ by construction |

Every gap is written to the ledger as `policy.unenforced`, so a session's evidence always
states what was *not* guaranteed.

## 5. Where state lives

```text
~/.agent-workspace/                       ($AW_HOME)
├── aw.db                           the ledger: one shared database, one row per event, all sessions (ADR 0012)
└── sessions/<ID>/
    ├── prompt.txt, harness.out, harness.err      headless sessions only
    └── workspace/                  the participant's working copy (mounted at /workspace)
```

The ledger is the only record of a session. `sessions` and `watch` both derive
from it; nothing keeps a second copy of state.

## 6. Evolution

| Concern | Now | Later |
|---|---|---|
| Control plane | In-process in `aw run`, or the `aw serve` service ([RFC 0004](rfcs/0004-platform-api-and-sdks.md) slice 1), over HTTPS with a certificate ([RFC 0025](rfcs/0025-serving-over-tls.md)) | |
| Participant access | Owner's own terminal, or, for a [shared session](sharing-a-session.md), a link or a terminal in the application's page, through the relay in `aw serve` ([RFC 0005](rfcs/0005-relay-and-joining.md)) | SSH ([ADR 0009](decisions/0009-participants-and-joining.md)) |
| Observing | `aw watch` tails the ledger | Relay streams the PTY to observers (M1) |
| Sandbox | Docker via CLI, with an internal network and an edge per session; on macOS 26, Apple's containers, a lightweight VM each ([RFC 0016](rfcs/0016-apple-container-sandbox.md)) | Firecracker microVM or a hosted sandbox provider |
| Ledger | One SQLite database behind `ledger.Store` ([ADR 0012](decisions/0012-sqlite-store.md)) | A server database behind the same interface when multi-host |
| Providers | Anthropic Messages API | OpenAI Responses API for Codex, others (M1) |
| Applications | Several on one service, each with its own keys, sessions, spending cap, usage and webhooks; SDKs for Go, Rust, TypeScript and Python; a [sample](building-an-application.md) ([RFC 0036](rfcs/0036-several-applications.md)) | |
| Money | A budget for each session, and a monthly cap for each application | |
