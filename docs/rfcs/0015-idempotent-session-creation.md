# RFC 0015: Idempotent session creation

- **Status:** Accepted · implemented
- **Created:** 2026-10-07
- **Component:** `internal/controlplane`, `internal/ledger`, `sdk/go`
- **Related:** [RFC 0004](0004-platform-api-and-sdks.md) (the service API), [RFC 0008](0008-headless-sessions.md) (headless sessions)

## Summary

`POST /v1/sessions` accepts an `Idempotency-Key` header. The first request with a key
creates the session. Any later request with the same key and the same body returns that
session, running or ended, instead of starting another. The same key with a different body
is refused. The Go SDK sends the key from a new `CreateSessionRequest.IdempotencyKey`
field. Keys are kept as long as the session's record.

## Motivation

An application that starts sessions cannot always know whether its request worked:

1. **A lost response.** The request reached `aw serve`, the session started, and the
   response was lost to a timeout or a dropped connection. Retrying starts a second agent
   doing the same work, spending twice.
2. **A crash in the caller.** Applications that run agents from a job queue or a durable
   workflow engine get at-least-once execution: after a crash, the step that started the
   session runs again. Without a key, every recovery starts a duplicate session.
3. **A restore.** An application restored from a backup sees work as not yet done that
   was in fact done after the backup was taken, and starts it again.

In all three the caller holds a stable identifier for the work (a job ID, a workflow step,
a task). What it lacks is a way to tell `aw serve` "this is the same request as before".
Payment and cloud APIs solve this the same way; the pattern is being standardised as the
[`Idempotency-Key` HTTP header](https://datatracker.ietf.org/doc/draft-ietf-httpapi-idempotency-key-header/).

Without it, every application that retries must keep its own map from work to session ID,
written before the request and read after a crash, and still cannot close the gap between
"request sent" and "ID received".

## Design

### The API

```http
POST /v1/sessions
Idempotency-Key: job-4711/attempt-1
Content-Type: application/json

{"manifest": "...", "prompt": "Summarise the open issues"}
```

| Case | Response |
|---|---|
| No header | As today: a new session, `201 Created` |
| A new key | A new session, `201 Created`. The key is stored with the session's ID |
| A key already used, with the same body | The existing session, `200 OK`, with `Idempotent-Replayed: true`. Nothing new starts, whatever the session's state: running, ended, interrupted |
| A key already used, with a different body | `422` with code `idempotency_key_reused`. Nothing starts |
| A key not 1 to 255 printable ASCII characters | `400` with code `invalid_request` |

"The same body" means the same manifest, prompt and output format, compared by a SHA-256
fingerprint of the three, as received. Two requests that differ only in the JSON's
whitespace or key order count as the same; two whose manifest text differs do not.

The request is validated first, as without a key, so a request that would be refused
never reserves its key. A repeat is answered before the check that a named workspace is
free, so retrying a request whose session is still running in that workspace returns the
session instead of a conflict.

### Storage

A table beside the events, in the same SQLite file every `aw` process on the machine
shares:

```sql
CREATE TABLE session_keys (
    key         TEXT NOT NULL PRIMARY KEY,
    session_id  TEXT NOT NULL,
    fingerprint TEXT NOT NULL,  -- hex SHA-256 of the request
    created     TEXT NOT NULL   -- RFC 3339, UTC
) WITHOUT ROWID;
```

The order on create:

1. Choose the session ID.
2. Insert the key row. The primary key makes this the decision: if two requests with one
   key arrive at once, at the same `aw serve` or at two sharing the file, exactly one
   insert succeeds. The other reads the winner's row and answers as a repeat.
3. Start the session as today.

If `aw serve` stops between steps 2 and 3, the key names a session with no events. A
repeat of that request, with the same fingerprint and so the same content, starts the
session under the reserved ID. A request whose key names a session with no events and a
different fingerprint is refused as above.

A key with no session yet may also belong to a request another process is starting at
this moment. So a repeat that finds no session within 30 seconds of the key's reservation
is answered `409 conflict`, "being created; retry shortly", and only a repeat after that
starts the session under the reserved ID. Within one process a lock makes the wait
unnecessary: a repeat waits until the first request has registered its session.

The table is schema version 2 of the store. Opening an older store upgrades it in place,
keeping its events; an older `aw` then refuses the upgraded store, as it refuses any newer
schema.

Interrupted sessions are not restarted: a repeat returns them with outcome `interrupted`,
and the caller decides what to do, with a new key.

### Retention

A key row is kept as long as the session's events are kept, and removed with them. The
local core never removes events today, so keys are kept indefinitely. A tenant-scoped
service (RFC 0004) scopes keys to the tenant: the primary key becomes `(tenant, key)`.

### The Go SDK

```go
s, err := c.CreateSession(ctx, aw.CreateSessionRequest{
    Manifest:       manifest,
    Prompt:         prompt,
    IdempotencyKey: "job-4711/attempt-1", // sent as the Idempotency-Key header
})
// s.Replayed reports whether an existing session was returned.
```

`CreateSessionRequest.IdempotencyKey` is not part of the JSON body. `Session` gains
`Replayed bool`, set from the response header. A `422` maps to an error with code
`idempotency_key_reused`. The SDK refuses a key that is not 1 to 255 printable ASCII
characters before sending it.

## Alternatives considered

- **The caller chooses the session ID.** Simpler to state, but session IDs are the
  service's namespace: callers would have to avoid each other's IDs, and IDs leak into
  paths and logs. A key is opaque and private to the caller.
- **Look the session up by a label in the manifest.** Requires a search before every
  create and still races between the search and the create.
- **A time-limited key**, as payment APIs keep for 24 hours. The restore case needs keys
  that outlive any short window, and the rows are small.
- **Return `409` for a repeat.** Makes every caller handle an error for the normal case
  of a retry. Returning the session is what the caller wanted.

## Security considerations

- A key is only meaningful to its caller. With tenants, keys are scoped per tenant, so one
  tenant cannot learn of or attach to another's session by guessing its key.
- A repeat returns the existing session's state, which the caller could already read with
  `GET /v1/sessions/{id}`. It reveals nothing new.
- The fingerprint check stops a caller reusing a key to start a different task under an
  old session's identity.
- Keys may contain identifiers from the caller's system. They are stored, never logged in
  full at info level, and never returned except to the caller that sent them.

## Open questions

- Whether `POST /v1/sessions/{id}/revoke` should accept the same header, so a retried
  revoke is a no-op. It already is in effect: revoking an ended session changes nothing.
- Whether `aw run` on the command line should take `--idempotency-key`, for scripts.

## Implementation status

Built on 2026-10-08: `internal/ledger` (schema version 2, `ReserveSessionKey`),
`internal/controlplane` (the header, the fingerprint, replays, refusals and recovery) and
`sdk/go` (`IdempotencyKey`, `Replayed`, `CodeIdempotencyKeyReused`). Tested: repeats while
running and after the end return the session; a reused key with a different request is
refused; eight concurrent requests start one session; bad keys are refused by the SDK and
by the service; a key whose session never started is answered 409 within the grace period
and started under its reserved ID after it; two store handles on one file reserving one
key concurrently produce one winner; a version 1 store is upgraded with its events kept.
The open questions are deferred: neither is needed by a caller yet.
