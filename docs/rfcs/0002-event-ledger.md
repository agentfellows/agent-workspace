# RFC 0002: Event ledger

- **Status:** Accepted · implemented for M0, stored in SQLite since [ADR 0012](../decisions/0012-sqlite-store.md)
- **Created:** 2026-09-26
- **Component:** `internal/ledger`
- **Related:** [ADR 0012](../decisions/0012-sqlite-store.md) (storage), [ADR 0006](../decisions/0006-jsonl-ledger-for-m0.md) (superseded)

## Summary

Every session has an append-only, totally ordered log of events. Components write facts to
it; nothing else holds session state. Live views, lists, replay and summaries are all derived
by folding over the ledger.

## Motivation

The product's value is **evidence of how someone worked**. Evidence must be complete,
ordered and tamper-evident, and written only by trusted components. A single log makes
replay and new views ("what did the agent do after the tests failed?") a matter of reading
the log, not changing every component.

## Design

### Event envelope

```json
{"seq":7,"time":"2026-09-26T14:03:11.52Z","session_id":"7K9PQ","source":"gateway",
 "type":"budget.consumed","data":{...}}
```

| Field | Meaning |
|---|---|
| `seq` | Strictly increasing from 1 within a session. Assigned by the writer; gaps mean loss. |
| `time` | UTC wall-clock at append. For display only; ordering comes from `seq`. |
| `session_id` | Owning session. |
| `source` | Writing component: `control-plane`, `gateway`, `sandbox`, `relay`. |
| `type` | `noun.verb` in past tense. |
| `data` | Type-specific payload (JSON object). Optional. |

### Event types

| Type | Source | Payload | Since |
|---|---|---|---|
| `session.created` | control-plane | `{name, duration, budget, harness, sandbox, labels?, app?, manifest_sha256?}` | M0 |
| `inputs.fetched` / `inputs.failed` | control-plane | `{files: [{name, bytes, sha256}]}` / `{name, reason}` (RFC 0018) | M1 |
| `sandbox.ready` | control-plane | `{gateway_url}` | M0 |
| `policy.unenforced` | control-plane | `{policy}` | M0 |
| `session.started` | control-plane | `{expires_at}` | M0 |
| `harness.started` / `harness.exited` | control-plane | `{harness}` / `{code}` | M0 |
| `model.request` | gateway | `{call, model, stream, bytes, max_tokens?}`; `call` numbers the session's model calls, and is repeated in the event that ends one (RFC 0034). Plus `effort` when the gateway set it (RFC 0020), `tools_sorted` when it rewrote the tools (RFC 0022), and `sent_as` when it asked the provider for the model by another name (RFC 0010) | M0 |
| `budget.consumed` | gateway | `{call, model, usage, tokens, cost_usd, price_unknown?, usage_estimated?, failed?, totals}`; `failed` is the provider's reason for breaking off its answer; `usage_estimated` when the call was cut off before the provider counted all of it (RFC 0003) | M0 |
| `budget.exhausted` | gateway | `totals` | M0 |
| `gateway.rejected` | gateway | `{path, reason}`, and `call` when it was a model call the record has already | M0 |
| `session.expired` | control-plane | — | M0 |
| `session.ended` | control-plane | `totals` or `{error}` | M0 |
| `sandbox.removed` | control-plane | — | M0 |
| `session.revoked` | control-plane | `{by}` | M1 |
| `session.idle` | control-plane | `{turn, idle_until, life_ends_at}`: a warm session waiting for a turn (RFC 0032) | M1 |
| `session.detached` | control-plane | —: `aw serve` stopped, and the agent runs on (RFC 0034) | M1 |
| `session.resumed` | control-plane | `{last_event, guessed, totals}`: another `aw serve` took over; what happened since `last_event` is in no record, and `guessed` is counted for model calls a crash cut (RFC 0034) | M1 |
| `turn.started` | control-plane | `{turn, prompt_bytes, prompt_sha256, expires_at, budget, idempotency_key?, fingerprint?}` (RFC 0032) | M1 |
| `turn.ended` | control-plane | `{turn, outcome, harness_exit_code, totals}` (RFC 0032) | M1 |
| `session.waiting` | control-plane | `{join_by}`: a shared session, ready, with no participant yet (RFC 0005) | M1 |
| `participant.joined` / `participant.reconnected` / `observer.joined` | relay | `{connection, transport}` (RFC 0005) | M1 |
| `participant.left` / `observer.left` | relay | `{connection, reason}`: `disconnected`, `moved`, `slow` or `ended` (RFC 0005) | M1 |
| `join.rejected` | relay | `{role, reason}`: `used` or `expired`, once for each token (RFC 0005) | M1 |
| `recording.started` / `recording.stopped` | relay | `{file, format}` / `{file, reason}` (RFC 0005) | M1 |

What an agent did inside a session, such as its tool calls, is not in the ledger. [RFC 0007](0007-telemetry.md)
sends it out as telemetry instead.

`budget.consumed` carries running `totals` so any reader can get current spend from the
latest event without replaying the whole log.

### Writer contract

```go
type Writer interface {
    Append(source, typ string, data any) (Event, error)
}
```

It must be safe for concurrent use and assign `seq` under the same lock as the write.
Appends are durable before returning.

A session whose event cannot be written, on a full disk for example, is stopped and ends with
outcome `error`: an agent must not go on acting with no record of it.

### Reader contract

`Events(sessionID, afterSeq) → events` returns a session's events with a greater `seq`, in
order. A reader polls with the last `seq` it has seen, so it can follow a ledger that is
being written. A `Store` adds a `Writer` per session and a list of sessions; storage is
SQLite ([ADR 0012](../decisions/0012-sqlite-store.md)). `aw events <id>` prints the
envelope above, one event per line.

## Alternatives considered

- **A JSONL file per session:** the M0 storage ([ADR 0006](../decisions/0006-jsonl-ledger-for-m0.md)),
  replaced by one SQLite database so that sessions can be queried together.
- **Event bus (NATS/Kafka):** needed for multi-host only. The `Writer` interface keeps the
  option open.

## Security considerations

- The sandbox and harness never get write access to the ledger. The ledger lives outside
  the mounted workspace.
- Tamper evidence: a hash chain (`prev_hash` in each event) is planned so that editing a past
  event is detectable. This is an open question on format.

## Open questions

- Hash chain format, and whether to sign the final hash at `session.ended`: proposed in
  [RFC 0037](0037-a-record-that-shows-changes.md).
- How long the ledger is kept. Prompts and answers are not in it, and are not to be (RFC 0007).

## Implementation status

M0: envelope and the M0 event types. Since ADR 0012 the store is one SQLite database,
`$AW_HOME/aw.db`, and sessions recorded as JSONL are imported. Folding into state lives in
`internal/replay`.
