# Agent Workspace

Open-source infrastructure for **delegated agent sessions**: an owner defines a workspace
(codebase, AI coding agent, time limit, budget, network and tool rules), hands it to a
person, and gets back a complete record of what happened. The owner's model key never
reaches the participant; every limit is enforced outside the agent.

## Objective

Be the platform that applications build on to hand people an AI coding agent under their
rules: assessments, training, company rollouts, contractor access, product trials.

- **No application concepts in the core.** No candidates, students, courses, scores or
  customers' customers. Applications use the public API and SDKs only (ADR 0008).
- **Participants are opaque IDs** chosen by the application; no names or emails. The
  platform never contacts participants; it returns join tokens and links (ADR 0009).
- **Enforce everything outside the harness** (ADR 0004). Record anything that isn't
  enforced as a `policy.unenforced` event.
- **Public API discipline:** version and document the API as if outside developers use it.

## Roadmap

Source of truth: [docs/milestones/](docs/milestones/). In short:

| Milestone | Goal | Status |
|---|---|---|
| M0 Local | manifest → sandbox → gateway → ledger → `aw watch` on one machine | Core done; manual run with a real agent in Docker pending |
| M1 Delegation | control plane service, relay (embedded terminal, hosted link, SSH), join tokens, revoke, egress and model/MCP enforcement, OpenAI metering | Planned |
| M2 Evidence | timeline and summary data, sandbox activity capture, tamper-evident ledger | Planned |
| M3 Public API and SDKs | tenants, templates, server and embed SDKs, webhooks, usage metering, spend caps | Planned |

Next RFCs to write: 0005 relay and joining, 0006 sandbox network policy (also evaluates a
hosted sandbox provider as a `sandbox.Provider`), 0007 timeline and summary.

## Conventions

- **Record decisions in docs as they're made:** ADRs in `docs/decisions/` (immutable once
  accepted; supersede instead), RFCs in `docs/rfcs/`, milestone status and known
  limitations in `docs/milestones/`. Update the index tables.
- Go, module `github.com/kannandreams/agent-workspace`, CLI `aw` (`cmd/aw`), one package per
  component under `internal/`. Public SDK packages will live under `sdk/`.
- Before finishing: `gofmt -l .`, `go vet ./...`, `go test ./...`.
- Environment: `AW_HOME` (state, default `~/.agent-workspace`), `AW_UPSTREAM_API_KEY`.
- License: Apache 2.0, provisional until the repository is made public.
