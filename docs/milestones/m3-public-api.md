# M3: Public API and SDKs

- **Status:** ⚪ Planned. [RFC 0036](../rfcs/0036-several-applications.md) is the design, a draft. It proposes to leave out some of what is below
- **Goal:** An application can use Agent Workspace entirely through the public API and SDKs:
  create templates and sessions, embed the participant's terminal, get webhooks, read
  usage.
- **Depends on:** M1 (control plane service, relay, join tokens), M2 (labels and telemetry).

## Exit criteria

- [ ] Tenants with API keys and write-only provider credentials
- [ ] Templates with immutable versions; `manifests:validate` matches the CLI exactly
- [ ] Sessions created via API return a join token, hosted link and SSH code
- [ ] Client/embed SDK renders a live terminal from a join token in any web page
- [ ] Server SDKs for Go, TypeScript and Python
- [ ] Signed webhooks with retries for session lifecycle events
- [ ] Per-tenant usage API and spend caps enforced by the gateway
- [ ] API reference and quickstart docs published
- [ ] A sample application in `examples/` that uses only the public API

## Work items

| Item | Package | Doc |
|---|---|---|
| Tenants, API keys, provider credentials | `internal/controlplane` | [RFC 0004](../rfcs/0004-platform-api-and-sdks.md) |
| Templates and versions | `internal/controlplane` | RFC 0004, [RFC 0001](../rfcs/0001-session-manifest.md) |
| Webhooks | `internal/controlplane` | RFC 0004 |
| Usage extraction and tenant caps | `internal/metering` (new), `internal/gateway` | RFC 0004, [RFC 0003](../rfcs/0003-model-gateway.md) |
| Server SDKs | `sdk/go`, `sdk/typescript`, `sdk/python` | RFC 0004 |
| Embed SDK | `sdk/embed` | RFC 0004, [ADR 0009](../decisions/0009-participants-and-joining.md) |
| Docs site and sample app | `docs/`, `examples/` | — |
