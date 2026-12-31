# RFC 0004: Platform API, tenants and SDKs

- **Status:** Draft · slice 1 implemented (see [Delivery in slices](#delivery-in-slices))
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
POST   /v1/manifests/validate              YAML or JSON → {ok, errors[], normalized}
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
POST   /v1/sessions/{id}/revoke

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

## Delivery in slices

The whole design above is M3. It is delivered in slices, each usable on its own, so an
application can drive sessions long before tenants and joining exist.

### Slice 1: one owner's service, headless sessions (implemented 2026-10-04)

`aw serve` runs the control plane as a long-running service on one machine, for one owner.
It is enough for an application to hand an agent a job and get back a result and a record.

| Endpoint | Does |
|---|---|
| `GET /v1/health` | `{"ok": true}`. The only call without a key |
| `POST /v1/manifests/validate` | `{manifest}` → `{ok, errors[]}`, every problem at once |
| `POST /v1/sessions` | `{manifest, prompt, output_format?, labels?}` → `201` with the session, before it runs |
| `GET /v1/sessions` | Every session in the store, newest first, including ones run by `aw run` |
| `GET /v1/sessions/{id}` | The session's state, folded from its record |
| `GET /v1/sessions/{id}/events?after=&limit=` | A page of events after a sequence number |
| `GET /v1/sessions/{id}/events?follow=1` | The same as server-sent events, ending after the session's last event |
| `GET /v1/sessions/{id}/output` | What the harness printed, marked as agent output. `?follow=1` streams it live ([RFC 0011](0011-harness-settings.md)) |
| `POST /v1/sessions/{id}/revoke` | Stops a session this service runs; it ends as `revoked` |
| `GET /v1/workspaces` | The named workspaces |
| `DELETE /v1/workspaces/{name}` | Delete one and its files (RFC 0009) |
| `GET /v1/capacity` | `{slots, used, free, draining}` ([RFC 0035](0035-a-fleet-of-workers.md)) |
| `PUT /v1/capacity` | `{draining}`: take no new sessions, or take them again |
| `POST /v1/fleet/join-codes` | On a fleet's server only: `{code, expires_at}`, for one machine to join with |
| `GET /v1/fleet/workers` | The fleet's machines, whether each is online, and what it says about itself |
| `PUT /v1/fleet/workers/{name}` | `{draining}`: give it no new sessions, or give it some again |
| `DELETE /v1/fleet/workers/{name}` | Take it out of the fleet at once |

What slice 1 decides:

- **One owner.** The service runs every session with the owner's upstream credential and
  one API key, from `AW_API_KEY` or a random key kept in `$AW_HOME/api-key` (owner-only).
  No tenants yet.
- **Loopback only.** There is no TLS yet, so the service refuses to listen on anything but
  loopback.
- **Headless only.** A prompt is required. Joining a session needs the relay (M1).
- **A manifest per request.** Templates and versions come later; the request carries the
  manifest itself, validated exactly as the CLI validates it.
- **Errors fail fast.** A bad manifest, a missing prompt, a harness the manifest does not
  allow, or a named workspace already in use is refused at once with `400` or `409`, and
  leaves no session behind.
- **The record is the API.** Session state is folded from the same store `aw run` writes
  (ADR 0012), so sessions run by the CLI appear too. Events keep the ledger's envelope.
- **Revoking.** Only a session run by this service process can be revoked through it.
  Stopping the service interrupts its running sessions.
- **The Go SDK** is `sdk/go` (package `aw`). Its types are the wire format, and the service
  uses them, so the two cannot drift.
- **Paths use `/validate` and `/revoke`**, not the `:verb` form first written here.

Errors are `{"error": {"code", "message"}}` with codes `unauthorized`, `not_found`,
`invalid_request`, `conflict` and `internal`.

### Later slices

Tenants, API keys per tenant and provider credentials; templates and versions; join and
observer tokens with the relay; webhooks; usage and spend caps; the TypeScript and Python
server SDKs and the embed SDK; TLS and listening beyond loopback.

## Security considerations

- Slice 1 holds one API key with full access, compared in constant time, and listens on
  loopback only. Anyone who can read `$AW_HOME/api-key` can run sessions on the owner's
  credential.
- `GET /output` returns content the agent wrote. It is served as plain text with
  `nosniff` and an `X-Agent-Workspace-Trust: agent-output` header; only the events are
  written by trusted components.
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

Slice 1, on 2026-10-04: `internal/controlplane`, `aw serve`, and the Go SDK in `sdk/go`,
with tests that drive the service through the SDK: a headless session followed to its end,
paging, revoking, stopping the service, authentication, validation and refusals, and
following a session run by `aw run`. Everything after slice 1 is not started.
