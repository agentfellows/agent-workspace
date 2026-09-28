# ADR 0008: A standalone, open-source platform with applications on top

- **Status:** Accepted
- **Date:** 2026-09-28

## Context

Delegated agent sessions (sandbox, gateway, relay, ledger, metering) are useful to many
kinds of product: assessment tools, training platforms, contractor-access portals, product
trials. If any one of those products' concepts leak into the core, it becomes hard to use
for the others.

## Decision

1. **Agent Workspace is a standalone platform.** It provides delegated agent sessions
   through a public API, server and client SDKs, a CLI, and webhooks.
2. **Applications are built only on the public API.** No application-specific code,
   concepts or data models live in this repository. The core has no notion of candidates,
   students, courses, scores or customers' customers.
3. **Open source.** The code is developed in the open at `github.com/kannandreams/agent-workspace`.
4. **Public API discipline from the start.** The API is versioned and documented as if
   outside developers use it, even while the first applications are our own. It opens to
   outside design partners once it's stable.
5. **Package layout.** One Go module (`github.com/kannandreams/agent-workspace`), one package
   per component under `internal/`, the `aw` CLI in `cmd/aw`. Components move to separate
   binaries only when they must run on different hosts.

## Consequences

- Every feature an application needs becomes platform API work, which keeps the API honest.
- `internal/` prevents importing the core directly; applications use the API and SDKs.
  Public Go packages (e.g. the server SDK) will live under `sdk/` deliberately.
- Licensed under Apache 2.0 for now (permissive, with a patent grant). This is provisional
  and will be confirmed, or replaced by a new ADR, before the repository is made public.
