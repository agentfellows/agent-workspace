# ADR 0006: One JSONL file per session as the M0 ledger

- **Status:** Superseded by [ADR 0012](0012-sqlite-store.md)
- **Date:** 2026-09-26

## Context

The ledger ([RFC 0002](../rfcs/0002-event-ledger.md)) is the source of truth for everything
that happens in a session. M0 runs on one machine, with one writer process per session and
any number of local readers (`watch`, `sessions`).

## Decision

Each session writes `~/.agent-workspace/sessions/<id>/ledger.jsonl`: one JSON event per line,
appended under a mutex and fsynced per event. Readers poll by byte offset and ignore a
trailing partial line.

## Consequences

- Nothing to install, human-readable, trivially copied or attached to a review, and
  `tail -f`/`jq` friendly.
- One writer per file. Multi-host deployments (M1+) need either a ledger service or SQLite
  per session. The `ledger.Writer` interface already abstracts this.
- Per-event fsync is slow at high rates. That's fine at agent-session event rates (a few per
  second) and can be batched later.
