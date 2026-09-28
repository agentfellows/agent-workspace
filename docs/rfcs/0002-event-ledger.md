# RFC 0002: Event ledger

- **Status:** Accepted · implemented for M0
- **Created:** 2026-09-26
- **Component:** `internal/ledger`
- **Related:** [ADR 0006](../decisions/0006-jsonl-ledger-for-m0.md)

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
| `session.created` | control-plane | `{name, duration, budget, harness, sandbox}` | M0 |
| `sandbox.ready` | control-plane | `{gateway_url}` | M0 |
| `policy.unenforced` | control-plane | `{policy}` | M0 |
| `session.started` | control-plane | `{expires_at}` | M0 |
| `harness.started` / `harness.exited` | control-plane | `{harness}` / `{code}` | M0 |
| `model.request` | gateway | `{model, stream, bytes}` | M0 |
| `budget.consumed` | gateway | `{model, usage, tokens, cost_usd, price_unknown?, totals}` | M0 |
| `budget.exhausted` | gateway | `totals` | M0 |
| `gateway.rejected` | gateway | `{path, reason}` | M0 |
| `session.expired` | control-plane | — | M0 |
| `session.ended` | control-plane | `totals` or `{error}` | M0 |
| `sandbox.removed` | control-plane | — | M0 |
| `session.revoked` | control-plane | `{by}` | M1 |
| `participant.joined` / `participant.left` / `observer.joined` | relay | `{who}` | M1 |
| `model.response` | gateway | content (for replay) | M2 |
| `tool.requested` / `tool.executed` | gateway (parsed from model traffic) | `{name, input}` / `{result}` | M2 |
| `command.executed`, `file.modified`, `test.executed`, `git.commit` | sandbox | varies | M2 |

`budget.consumed` carries running `totals` so any reader can get current spend from the
latest event without replaying the whole log.

### Writer contract

```go
type Writer interface {
    Append(source, typ string, data any) (Event, error)
}
```

It must be safe for concurrent use and assign `seq` under the same lock as the write.
Appends are durable before returning (M0: fsync per event).

### Reader contract

`ReadFrom(path, offset) → (events, nextOffset)` returns only complete lines. A trailing
partial line is left for the next call, so a reader can safely poll a ledger that is being
written.

## Alternatives considered

- **SQLite per session:** better querying, and likely in a later milestone. A JSONL file is
  simpler to inspect and to attach to a review for now.
- **Event bus (NATS/Kafka):** needed for multi-host only. The `Writer` interface keeps the
  option open.

## Security considerations

- The sandbox and harness never get write access to the ledger. The ledger lives outside
  the mounted workspace.
- Tamper evidence: a hash chain (`prev_hash` in each event) is planned so that editing a past
  event is detectable. This is an open question on format.

## Open questions

- Hash chain format, and whether to sign the final hash at `session.ended`.
- Retention and redaction of prompt/response content (M2) for privacy.

## Implementation status

M0: JSONL writer and reader, envelope, and the M0 event types. Folding into state lives in
`internal/replay`.
