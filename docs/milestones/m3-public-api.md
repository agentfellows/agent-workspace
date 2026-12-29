# M3: Public API and SDKs

- **Status:** ✅ Done on 2026-12-28: built, and checked on one machine. [RFC 0036](../rfcs/0036-several-applications.md) is the design
- **Goal:** An application can use Agent Workspace entirely through the public API and SDKs:
  create sessions, embed the participant's terminal, get webhooks, read
  usage.
- **Depends on:** M1 (control plane service, relay, join tokens), M2 (labels and telemetry).

## Exit criteria

- [x] Applications, each with keys of its own, that see only their own sessions
- [x] A page of the application shows a session's live terminal, from a join link (RFC 0005)
- [x] Server SDKs for Go, Rust, TypeScript and Python, the last two on npm and PyPI since 2026-12-29
- [x] Signed webhooks with retries for session lifecycle events
- [x] Usage and a spending cap for each application
- [x] API reference ([`openapi.json`](../openapi.json)) and a [guide](../building-an-application.md) published
- [x] A sample application in `examples/` that uses only the public API

Left out by RFC 0036: templates stored in the service, and model keys sent over the API. Codes to join by SSH are in issue #22.

## Known limitations

- Not yet run on a cloud. With a real model it ran once, on one Mac (RFC 0036).
- The Rust SDK is not on crates.io, where its name belongs to another project.
- A message that a webhook's address refuses for three days is dropped. The session is still there to read.

## Work items

| Item | Package |
|---|---|
| 1. Applications, keys, and each seeing only its own. Built | `internal/apps`, `internal/apihttp`, `internal/controlplane`, `internal/fleet`, `cmd/aw` |
| 2. Usage and the spending cap. Built | `internal/ledger`, `internal/fleet`, `internal/controlplane` |
| 3. Webhooks. Built | `internal/controlplane`, `internal/fleet` |
| 4. The OpenAPI file, and the TypeScript and Python SDKs. Built | `sdk/`, `internal/apigen` |
| 5. A sample application, and a page that explains it all. Built | `examples/`, `docs/` |
