# Technical flows

Status: living document · Last updated: 2026-12-25
Related: [architecture](architecture.md), RFCs [0001](rfcs/0001-session-manifest.md) · [0002](rfcs/0002-event-ledger.md) · [0003](rfcs/0003-model-gateway.md) · [0004](rfcs/0004-platform-api-and-sdks.md)

How requests, data and control move through Agent Workspace, end to end. Each flow is
marked **Built** or **Planned**, with its milestone.

## 1. Actors and components

```text
 Application (your product)                              Participant (your user)
   server: secret API key                                  browser, terminal, or ssh
        │ server SDK / REST                                      │ join token
        ▼                                                        ▼
 ┌──────────────┐   provisions   ┌──────────────┐   PTY    ┌──────────────┐
 │ Control plane│───────────────►│   Sandbox    │◄────────►│    Relay     │──► observers (read-only)
 │  API, tenants│                │ container/VM │          └──────────────┘
 │  lifecycle   │───┐            │ /workspace + │
 └──────┬───────┘   │ configures │ agent binary │
        │           ▼            └──────┬───────┘
        │    ┌──────────────┐           │ every model call
        │    │   Gateway    │◄──────────┘
        │    │ key, budget, │──────────────────► model provider (Anthropic, OpenAI, …)
        │    │ expiry, rules│
        │    └──────┬───────┘
        ▼           ▼
 ┌─────────────────────────────┐      ┌───────────────────────────────┐
 │ Ledger (per-session events) │─────►│Telemetry · Metering · Webhooks│──► application
 └─────────────────────────────┘      └───────────────────────────────┘
```

| Component | Status |
|---|---|
| Manifest, ledger, gateway, Docker sandbox, `aw watch` TUI | **Built (M0)**, single machine |
| Network enforcement, model enforcement, and `aw serve` for headless sessions, with Go and Rust SDKs | **Built (M1)** |
| Relay, join and observer links, `<aw-terminal>` ([Sharing a session](sharing-a-session.md)) | **Built (M1)**, from a browser |
| SSH joining, MCP allow-list | Planned (M1) |
| Telemetry to an OpenTelemetry collector: sessions, turns, model calls, tool calls, blocked connections, a count of changed files, and an application's labels | **Built (M2)**, RFC 0007 |
| Several applications on one service: a key for each, a spending cap, usage and webhooks | **Built (M3)**, RFC 0036 |
| SDKs for servers in Go, Rust, TypeScript and Python, and an OpenAPI file | **Built (M3)**, RFC 0036 |

## 2. Trust boundaries

```text
 TRUSTED (Agent Workspace runs it)            │  UNTRUSTED (participant controls it)
                                              │
 control plane · gateway · relay · ledger     │  agent (Claude Code, OpenCode, …)
 tenant's provider key                        │  anything typed in the terminal
 session record                               │  files in /workspace
                                              │  the join token and session token (one session only)
```

Nothing on the right can change a limit or write to the record
([ADR 0004](decisions/0004-enforce-boundaries-outside-the-harness.md)). The application's
secret API key never reaches the participant ([ADR 0009](decisions/0009-participants-and-joining.md)).

## 3. Core flow: one delegated session

### 3.1 Define a template

```text
application ──► POST /v1/templates {manifest}      validated by internal/manifest (same as the CLI)
                  ◄── { id: "tmpl_…", version }       immutable versions
```
- **Built (M0):** manifest file and `aw manifest validate`.
- **Planned (M3):** templates API.

### 3.2 Create a session

```text
application server ──► POST /v1/sessions { template, participant: "user_4821", overrides?, webhook? }
                         │ participant is an opaque ID chosen by the application: no name, no email
                         │ ─► ledger: session.created
                         ◄── { id: "7K9PQ", join_token, join_url, ssh_code }
```
- **Built (M1), in a smaller form:** `POST /v1/sessions {manifest, prompt}` starts a headless session
  ([How the service API works](service-api.md)). On the command line, `aw run` does the same.
- **Built (M1):** a session with `sharing.join`, and links to join it from `POST /v1/sessions/{id}/join-tokens`.
- **Built (M3):** a key for each application, and webhooks. The address for them belongs to the
  application, not to one request ([RFC 0036](rfcs/0036-several-applications.md)).
- **Left out:** templates. An application keeps its own session files.
- The platform never contacts the participant. The application delivers the join however it likes.

### 3.3 Join and provision

```text
participant ──► embedded terminal (client SDK) │ hosted join link │ ssh join@… + code
                    │ relay checks the join token (single use, short-lived)
                    ▼
control plane:
  1. clone repo at pinned commit into a fresh workspace
  2. create sandbox (only /workspace mounted, caps dropped, limits set)
  3. inject env:  ANTHROPIC_BASE_URL = gateway
                  ANTHROPIC_API_KEY  = aw-sess-… (session token, not the real key)
  4. record any policy the sandbox can't enforce ─► ledger: policy.unenforced
  5. run setup commands                          ─► ledger: sandbox.ready
  6. start the clock                             ─► ledger: session.started {expires_at}
  7. attach the participant's terminal           ─► ledger: harness.started
```
- **Built (M0):** steps 1–7 on one machine, terminal attached locally.
- **Built (M1):** the sandbox has no route out except its edge ([How the edge works](edge.md)).
- **Built (M1):** joining from a browser. The sandbox is prepared when the session is created, and the
  clock starts when the participant joins ([Sharing a session](sharing-a-session.md)).
- **Planned:** joining over SSH.

### 3.4 Every model call (the hot path)

```text
agent ──POST /v1/messages (x-api-key: aw-sess-…)──► gateway
                                                     │ 1. token valid for this session?          else 401
                                                     │ 2. expired? session or tenant budget used? else 403 + gateway.rejected
                                                     │ 3. model allowed?                          else 403
                                                     │ 4. swap to the tenant's key, forward      ─► ledger: model.request
                                                     ▼
                                                  provider
                                                     │ streaming response passes through untouched
                                                     ▼
                                     meter reads usage at end of stream ─► ledger: budget.consumed {tokens, cost, totals}
                                                                          [─► budget.exhausted, once]
```
- **Built:** every step, with the session's budget and Anthropic metering (RFC 0003). Step 3
  applies when the manifest sets `agent.model`.
- **Planned:** the MCP allow-list and OpenAI metering (M1); tenant caps (M3).

### 3.5 Watching live

```text
Built:         aw watch <id>  ──polls──► the ledger   (timer, budget bars, event feed)
               GET /v1/sessions/{id}/events?follow=1  (server-sent events)
               observer ──► relay ──► read-only copy of a shared session's terminal
```

### 3.6 Ending

```text
participant exits           ─► harness.exited ─► session.ended {totals} ─► sandbox destroyed ─► sandbox.removed
clock reaches expires_at    ─► session.expired ─► sandbox destroyed (kills the agent) ─► session.ended
application revokes         ─► session.revoked ─► same as expiry
budget used up              ─► model calls refused; the participant can still type and run commands until time runs out
```
On `session.ended` the platform sends a signed webhook to the application, if it has an address for them.

### 3.7 After the session

```text
M0:  aw events <id> | jq                  raw record
M2:  OpenTelemetry collector              model calls, tool calls, blocked connections (RFC 0007)
```
Applications build their own review experience (annotations, grading, reports) on this data.

## 4. Metering (Planned, M3)

```text
ledger events ──► usage extractor (idempotent: session_id + seq) ──► usage records per tenant
                                                                       │
                                                                       ├──► GET /v1/usage  (applications bill their own customers from this)
                                                                       └──► tenant spend total ──► gateway tenant-cap check
```
- Bring your own provider key: usage is metered for caps and reporting only.
- The platform does not invoice an application's end customers. That's the application's job.

## 5. How applications use the flow

Every application runs the same pipeline with different defaults. Examples:

| Application | Template | Session | Joining | What it builds on top |
|---|---|---|---|---|
| Technical assessment | Repo + task, 45–90 min, small budget | One per participant | Embedded terminal or link | Review notes, grading, debriefs |
| Training and courses | One per lesson | Many at once (a cohort) | Embedded in the course site | Grading, progress, instructor view |
| Team AI rollout | Team environment | Long-lived, renewable | SSO in the company portal | Team caps, audit export |
| Contractor access | Real repo, one branch | Days, with daily caps | Hosted link | Approvals, access reviews |
| Incident support | Snapshot of a system | Hours, usually watched live | SSH code | Post-incident report |
| Product trials | Sample repo | Minutes, tiny budget | Anonymous hosted link | Conversion analytics |

Capabilities these need beyond the core flow, and where they live:

| Capability | Component |
|---|---|
| Bulk session creation (cohorts, events) | control plane API |
| Multi-session observer view | relay |
| Long-lived, renewable sessions | control plane lifecycle, sandbox persistent volumes |
| Tenant and per-team spend caps | gateway (hierarchical budgets) |
| Anonymous participants, abuse limits | control plane, gateway rate limits |
| Tamper-evident, signed record | ledger (M2) |

None of these change §3. They add policy and lifecycle options around it.

## 6. Build vs buy

| Component | Plan | Alternative |
|---|---|---|
| Sandbox | Docker now; Firecracker for hosted | A hosted sandbox provider (E2B, Daytona or similar) behind `sandbox.Provider`; evaluate in RFC 0006 |
| Gateway | Build: it's where the guarantees live | An existing LLM gateway as a fallback, losing session-level control |
| Relay | Build on Charm Wish (SSH) and xterm.js (browser) | — |
| Ledger | SQLite now ([ADR 0012](decisions/0012-sqlite-store.md)); a server database behind the same store interface later | — |
