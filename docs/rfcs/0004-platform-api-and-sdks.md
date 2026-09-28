# RFC 0004: Platform API, tenants and SDKs

- **Status:** Draft
- **Created:** 2026-09-28
- **Component:** `internal/controlplane` (new), `sdk/` (new)
- **Related:** [ADR 0008](../decisions/0008-standalone-open-source-platform.md), [ADR 0009](../decisions/0009-participants-and-joining.md), [RFC 0001](0001-session-manifest.md), [RFC 0003](0003-model-gateway.md)

## Summary

The public, versioned API that applications use to create templates and sessions, let
participants join, observe and revoke sessions, read what happened, and meter usage. Plus a
server SDK, a client/embed SDK, and signed webhooks.

## Design

### Resources

| Resource | What it is |
|---|---|
| **Tenant** | An application account. Owns everything below and has its own spend cap. |
| **API key** | Secret, server-side, scoped to a tenant (and optionally to read-only). |
| **Provider credential** | The tenant's model API key. Write-only: encrypted at rest, decrypted only inside the gateway, never returned. |
| **Template** | A named session setup. The body is a manifest ([RFC 0001](0001-session-manifest.md)). Versions are immutable. |
| **Session** | One run of a template version for one participant (opaque ID). Has a ledger. |
| **Join token** | Single-use, short-lived credential that lets one participant attach to one session. |
| **Webhook endpoint** | Where the tenant receives signed lifecycle events. |

### Endpoints (`/v1`, JSON)

```text
POST   /v1/manifests:validate              YAML or JSON → {ok, errors[], normalized}
POST   /v1/templates                       create (name, manifest)
POST   /v1/templates/{id}/versions         new immutable version
GET    /v1/templates · GET /v1/templates/{id}

POST   /v1/sessions                        {template_version, participant, overrides?, webhook?, prewarm?}
                                           → {id, join_token, join_url, ssh_code, expires_at}
POST   /v1/sessions/{id}/join-tokens       issue a fresh token (e.g. participant lost the link)
POST   /v1/sessions/{id}/observer-tokens   read-only viewing token (RFC 0005)
GET    /v1/sessions?status=&participant=   list
GET    /v1/sessions/{id}                   current state (fold of the ledger)
GET    /v1/sessions/{id}/events            ledger, paginated; ?follow=1 streams (SSE)
GET    /v1/sessions/{id}/timeline          M2
GET    /v1/sessions/{id}/summary           M2
POST   /v1/sessions/{id}:revoke

PUT    /v1/provider-credentials/{provider} write-only
GET    /v1/usage?from=&to=&group_by=       metered usage for billing your own customers
PUT    /v1/spend-cap                       tenant-wide monthly cap
POST   /v1/webhook-endpoints · DELETE …
PUT    /v1/embed-origins                   origins allowed to embed the terminal (RFC 0005)
```

Overrides let an application tighten a template per session (shorter duration, smaller
budget) but never loosen it.

### Webhooks

`session.created`, `session.started`, `session.expired`, `session.revoked`,
`session.ended`, `budget.exhausted`. Signed with a per-endpoint secret, delivered at least
once with retries, idempotent by event ID.

### SDKs

| SDK | Runs in | Credential | Languages (first) |
|---|---|---|---|
| Server | Application backend | Secret API key | Go, TypeScript, Python |
| Client/embed | Browser | Join token only | TypeScript (web component + React wrapper around xterm.js) |

```ts
// server
const s = await aw.sessions.create({
  template: "tmpl_linked_lists", participant: "user_4821",
  overrides: { budget: { usd: 3 }, duration: "60m" },
});
// → pass s.joinToken to the browser

// browser
<aw-terminal token="…"></aw-terminal>
```

### Metering and caps

Usage is extracted from ledgers (`budget.consumed`, lifecycle events) into append-only,
idempotent usage records per tenant. The gateway checks the tightest remaining limit
(tenant cap, then session budget) before each model call. The platform reports usage and
never invoices an application's customers.

### Versioning

URL-versioned (`/v1`). Additive changes only within a version. Breaking changes need a new
version and a deprecation window.

## Security considerations

- API keys and provider credentials are hashed or encrypted at rest; provider keys are
  decrypted only inside the gateway process.
- Every request is scoped to a tenant; cross-tenant access is covered by tests.
- Join tokens are single-use, bound to one session, short-lived, and useless for any API call.

## Open questions

- Multi-user tenants (members, roles) in the platform, or left entirely to applications?
- Should the platform offer managed model access (it pays the provider and passes costs
  through), or bring-your-own-key only?
- Hosted join page branding: can applications customise it?

## Implementation status

Not started. M0 has an in-process control plane (`internal/session`) and the CLI.
