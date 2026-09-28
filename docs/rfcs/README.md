# RFCs

Designs for components and interfaces. Template: [0000-template.md](0000-template.md).

| # | Title | Component | Status |
|---|---|---|---|
| [0001](0001-session-manifest.md) | Session manifest | `internal/manifest` | Accepted · partially implemented (M0) |
| [0002](0002-event-ledger.md) | Event ledger | `internal/ledger` | Accepted · implemented for M0 |
| [0003](0003-model-gateway.md) | Model gateway | `internal/gateway` | Accepted · partially implemented (M0) |
| [0004](0004-platform-api-and-sdks.md) | Platform API, tenants and SDKs | `internal/controlplane`, `sdk/` | Draft |
| [0005](0005-relay-and-joining.md) | Relay and joining | `internal/relay`, `cmd/aw-shim`, `sdk/embed` | Draft |

Upcoming:

- **0006 Sandbox network policy** (M1): internal network, egress proxy, allow-lists; evaluates a hosted sandbox provider (E2B, Daytona or similar) as a `sandbox.Provider` backend.
- **0007 Timeline and summary** (M2): timeline model and summary contents.
