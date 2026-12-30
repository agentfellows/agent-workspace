# M2: Evidence

- **Status:** 🟡 In progress: telemetry is built, the tamper-evident ledger is not
- **Goal:** An owner can trust the record of a session, and study what agents do across
  many sessions with the monitoring tools they already have.

Until 2026-12-28 this milestone was a timeline and a summary for people to read, in `aw`
itself. The maintainer chose telemetry instead: tools for looking at it exist, and what is
worth seeing differs from one kind of agent to the next
([RFC 0007](../rfcs/0007-telemetry.md)).

## Exit criteria

- [x] A session's model calls, tool calls and blocked connections reach any OpenTelemetry
      collector, and a collector that is away loses nothing within the outbox's limit
- [x] An application can put its own run ID on a session, and find it on all the session's data
- [x] No prompt, command or result is in the ledger or in telemetry
- [ ] The ledger is tamper-evident (hash chain)

## Work items

| Item | Package | Doc |
|---|---|---|
| Outbox and publisher (built) | `internal/ledger`, `internal/telemetry` | [RFC 0007](../rfcs/0007-telemetry.md) |
| Labels on a session (built) | `internal/controlplane`, `internal/session`, `sdk/` | RFC 0007 |
| Tool calls, read from model traffic (built) | `internal/gateway` | RFC 0007 |
| Count of files changed (built) | `internal/session` | RFC 0007 |
| Ledger hash chain | `internal/ledger` | [RFC 0037](../rfcs/0037-a-record-that-shows-changes.md), a parked draft |
| How long the ledger is kept | `internal/ledger` | RFC 0002 open questions |
