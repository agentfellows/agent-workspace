# M3: Public API and SDKs

- **Status:** 🟡 In progress. [RFC 0036](../rfcs/0036-several-applications.md) is the design, accepted on 2026-12-28
- **Goal:** An application can use Agent Workspace entirely through the public API and SDKs:
  create sessions, embed the participant's terminal, get webhooks, read
  usage.
- **Depends on:** M1 (control plane service, relay, join tokens), M2 (labels and telemetry).

## Exit criteria

- [x] Applications, each with keys of its own, that see only their own sessions
- [x] A page of the application shows a session's live terminal, from a join link (RFC 0005)
- [x] Server SDKs for Go, Rust, TypeScript and Python
- [x] Signed webhooks with retries for session lifecycle events
- [x] Usage and a spending cap for each application
- [ ] API reference and quickstart docs published
- [ ] A sample application in `examples/` that uses only the public API

Left out by RFC 0036: templates stored in the service, and model keys sent over the API. Codes to join by SSH are in issue #22.

## Work items

| Item | Package |
|---|---|
| 1. Applications, keys, and each seeing only its own. Built | `internal/apps`, `internal/apihttp`, `internal/controlplane`, `internal/fleet`, `cmd/aw` |
| 2. Usage and the spending cap. Built | `internal/ledger`, `internal/fleet`, `internal/controlplane` |
| 3. Webhooks. Built | `internal/controlplane`, `internal/fleet` |
| 4. The OpenAPI file, and the TypeScript and Python SDKs. Built | `sdk/`, `internal/apigen` |
| 5. A sample application, and a page that explains it all | `examples/`, `docs/` |
