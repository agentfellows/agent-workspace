# ADR 0012: Session ledgers in one SQLite database, behind a store interface

- **Status:** Accepted
- **Date:** 2026-10-04
- **Supersedes:** [ADR 0006](0006-jsonl-ledger-for-m0.md)

## Context

ADR 0006 gave each session its own `ledger.jsonl`. That was right for proving the core
loop: nothing to install, and readable with `cat` and `jq`. Using it showed its limits:

- **Nothing can be asked across sessions** without opening every file. "What did all the
  sessions that ran out of budget cost?" or "which models really answered?" means writing a
  script.
- **`aw sessions` reads every ledger in full** on every call, and gets slower with each
  session kept.
- **The format is the interface.** `aw watch` polls a byte offset into a file, and tests
  read files by path. Nothing could store a ledger anywhere else without changing every
  reader.

A future hosted deployment (M3) will need a ledger that is not a local file. That needs a
seam now, not a format.

## Decision

1. **One SQLite database, shared by all sessions:** the single file `$AW_HOME/aw.db`. Inside
   it is one table, `events`, and a session is the set of rows carrying its `session_id`.
   There is no database or table per session. The point is to ask questions across
   sessions. (SQLite keeps two working files beside it, `aw.db-wal` and `aw.db-shm`, which
   belong to the same database.)
2. **Behind a store interface.** `ledger.Store` creates a `Writer` per session, reads a
   session's events after a sequence number, and lists sessions. The control plane, the
   gateway, `aw watch`, `aw sessions` and `aw events` use only that interface. A server
   database for a hosted deployment is another implementation of it.
3. **The event is unchanged.** One row per event: `session_id`, `seq`, `time`, `source`,
   `type`, and `data` holding the same JSON payload as before. The primary key is
   `(session_id, seq)`, so a sequence number cannot be used twice. `seq` is still assigned
   by the session's writer under its lock, and a failed write does not use one up.
4. **Durable and shared.** Write-ahead logging, so `aw watch` reads while `aw run` writes,
   and several sessions can run at once. `synchronous=FULL`, so an event is on disk before
   `Append` returns, as the per-event fsync was. Writers in different processes wait up to
   10 seconds for each other.
5. **A pure Go driver,** `modernc.org/sqlite`. The edge image is the `aw` binary built with
   `CGO_ENABLED=0` into a `scratch` image, and a C-based driver would break that.
6. **The schema is versioned** in SQLite's `user_version`. A database written by a newer
   `aw` is refused, not misread.
7. **Old sessions are imported, not lost.** When `aw` opens the store, any
   `sessions/<id>/ledger.jsonl` the store does not hold yet is imported in one transaction,
   with its original sequence numbers and times. The file is read, never changed or
   removed.
8. **The file-friendly view is kept as a command.** `aw events <id>` prints the session as
   one JSON event per line, byte for byte what `ledger.jsonl` held.
9. **The session folder stays** for what is not the record: `prompt.txt`, `harness.out`,
   `harness.err` and an unnamed session's `workspace/`.
10. **Workspaces are not moved into the database.** A named workspace's exclusive use is an
    OS file lock, which is released by the kernel if `aw` dies. A row in a table would
    have to be cleaned up after a crash. Its `meta.json` stays beside it until the
    workspace store itself needs to be remote.

## Consequences

- Questions across sessions are SQL. For example:

  ```sql
  SELECT json_extract(data, '$.outcome') AS outcome, COUNT(*) AS sessions,
         SUM(json_extract(data, '$.cost_usd')) AS cost_usd
  FROM events WHERE type = 'session.ended' GROUP BY outcome;
  ```

- Checked on 2026-10-04 with the 27 real sessions recorded earlier that day: all were
  imported, and `aw events` reproduced every one of their files byte for byte.
- The `aw` binary grows from 12.7 MB to 18.8 MB, from the SQLite engine compiled in Go.
- `tail -f` and `jq` on a file are replaced by `aw events <id>`, `aw watch <id>`, and the
  `sqlite3` shell on `aw.db`.
- Everything still sits on one machine. Several hosts writing one ledger needs the server
  implementation of the store, which is not built.
- Tamper evidence is unchanged: a hash chain is still planned for M2 (RFC 0002). Rows in a
  database are no harder to edit than lines in a file.
- Deleting a session's folder no longer deletes its record. Retention needs a command of
  its own when it is needed.
