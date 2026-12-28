# M4: Fleet

- **Status:** 🟡 In progress: the trial of the line, a better worker and the record in Postgres are done
- **Goal:** One server runs sessions on many machines, and an application talks to it as it
  talks to one `aw serve`.

It is built after telemetry (M2) and does not wait for M3. The design is
[RFC 0035](../rfcs/0035-a-fleet-of-workers.md), accepted on 2026-12-28.

## Exit criteria

- [ ] A machine behind a home router joins with one code, and opens no port
- [ ] An application written for `aw serve` works with the fleet by changing its address
- [x] Sessions wait when every worker is full, and none is started twice
- [x] A worker that goes silent ends its sessions with an error that says why
- [x] No sandbox can reach the server

## Work items

| Item | Package | Doc |
|---|---|---|
| Trial of the line (done) | `bench/` | [RFC 0035](../rfcs/0035-a-fleet-of-workers.md) |
| Free slots, refusing when full, draining (built) | `internal/controlplane` | RFC 0035 |
| Record in Postgres, longer session IDs (built) | `internal/fleet`, `internal/session` | RFC 0035 |
| Server, joining, the line and passing sessions on (built) | `internal/fleet` | RFC 0035 |
| Queue and placement (built) | `internal/fleet` | RFC 0035 |
| Terminals and model calls through the server (model calls built) | `internal/fleet`, `internal/relay` | RFC 0035 |
| Guides | `docs/` | RFC 0035 |
