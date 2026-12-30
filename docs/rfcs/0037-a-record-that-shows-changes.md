# RFC 0037: A record that shows if it was changed

- **Status:** Draft · parked on 2026-12-30: a proposal, not planned for now, and nothing of it is built
- **Created:** 2026-12-29
- **Component:** `internal/ledger`, `internal/fleet`, `internal/record`, `cmd/aw`, `sdk/`
- **Related:** [RFC 0002](0002-event-ledger.md) (the record; this answers its open question on a hash chain), [ADR 0012](../decisions/0012-sqlite-store.md) (where it is stored), [RFC 0007](0007-telemetry.md) (telemetry), [RFC 0035](0035-a-fleet-of-workers.md) (the fleet), [RFC 0036](0036-several-applications.md) (webhooks), [M2](../milestones/m2-evidence.md)

## In short

`aw` records what happened in a session: when it ran, what it cost, which hosts were blocked. Today that record is rows in a database. Whoever can open the database can change a row, and nobody can tell.

With this design, each event carries a **fingerprint** of itself and of the event before it. Change, remove or move one event, and the fingerprints after it no longer fit. `aw verify` finds the place.

```text
 event 1            event 2            event 3
 created            cost $0.02         ended
 hash: 0647… ─────► hash: b23f… ─────► hash: 5bcc…  ──► a copy goes to the application
       part of 2's        part of 3's
```

The last fingerprint stands for the whole record. A copy of it goes to the application when the session ends. So even somebody who rewrites the record from start to end is found out: their last fingerprint differs from the application's copy.

## Words used here

| Word | What it is |
|---|---|
| **Event** | One line of a session's record, such as `session.started` |
| **Hash** | A fingerprint: 64 characters worked out from some text. Another text gives another hash, and nobody can make a text to fit a given one |
| **Hash chain** | Each hash is worked out from the event and the hash before it |
| **Seal** | The hash of `session.ended`, with its number. It stands for all the events up to there |

## What it finds, and what it cannot

| Somebody | Found by |
|---|---|
| Changes, removes, adds or swaps events, and leaves the hashes | `aw verify`, on its own |
| Damages the file by accident: a bad disk, a bad copy | `aw verify`, on its own |
| Cuts off the last events | `aw verify`: the session has no end. If a new end was written, the seal |
| Changes an event and works out all later hashes again | The seal, compared with a copy kept elsewhere |
| Deletes a whole session | Whoever has its seal: the session is gone |
| Controls the machine **while the session runs** | **Nothing.** They can have false events written in the first place |

A hash chain without a copy elsewhere is weak: whoever can edit the database can also work the hashes out again. That is why the seal goes out as soon as the session ends.

## Patterns it follows

| Known tool | What we take from it |
|---|---|
| Git | Each commit's ID covers its content and the commit before it, so history cannot be changed unnoticed |
| [AWS CloudTrail's log file validation](https://docs.aws.amazon.com/awscloudtrail/latest/userguide/cloudtrail-log-file-validation-digest-file-structure.html) | SHA-256 fingerprints, each file holding that of the one before, and a command that checks them |
| [systemd's journal](https://www.freedesktop.org/software/systemd/man/latest/journalctl.html) | What proves the log is kept away from the machine that writes it |

## Design

### 1. The hash of an event

An event gets one new field, `hash`, always the last one:

```json
{"seq":3,"time":"2026-12-29T14:03:11.522468Z","session_id":"7K9PQ","source":"control-plane","type":"session.ended","data":{"outcome":"completed"},"hash":"5bcc…"}
```

The hash is the SHA-256 of two things, one after the other:

1. the hash of the event before, as its 64 characters, or nothing for the first event;
2. this event's line as `aw events` prints it, without `hash`.

So anybody can check a record without `aw`. This is a whole checker, in Python:

```python
import hashlib, json, sys

before = ""
for number, line in enumerate(sys.stdin, 1):
    event, _, mark = line.rstrip("\n").rpartition(',"hash":"')
    want = hashlib.sha256((before + event + "}").encode()).hexdigest()
    if mark != want + '"}' or json.loads(line)["seq"] != number:
        sys.exit(f"changed at line {number}")
    before = want
print(f"intact: {number} events, {before}")
```

The line must come out the same, to the byte, from SQLite, from Postgres and over the API. It should already: times are kept to the microsecond in both, and Postgres keeps the text of `data` as it was given. A test with fixed lines will hold it, so that a later version of `aw` cannot change the form unnoticed.

### 2. Writing it

- **When:** as the event is stored, in the same write. The writer remembers the last hash, and reads it from the database when it starts.
- **After a restart** of `aw serve` ([RFC 0034](0034-shared-sessions-survive-a-restart.md)), the chain goes on from the last event stored.
- **Cost:** the hash of a 400-byte event takes 0.2 millionths of a second. Putting the event on disk takes thousands of times longer.
- **Storage:** a new column `hash`, in SQLite and in Postgres.
- **Sessions from before** have no hashes and get none. Adding them now would vouch for a record that nobody watched. One that was running during the upgrade stays without, too.

### 3. The seal

The seal is the number and hash of `session.ended`. A few events can come after it, such as `workspace.released`. They are in the chain, and not under the seal.

A session that has ended shows it:

```json
{"id": "7K9PQ", "status": "ended", "outcome": "completed", "seal": {"events": 41, "hash": "5bcc…"}}
```

| Where the copy goes | How |
|---|---|
| The application, by webhook | `session.ended` holds the session, so the seal is in it. The message is signed already |
| The application, when it asks | `GET /v1/sessions/{id}`, and the same in the SDKs |
| Your OpenTelemetry collector | `aw.seal.events` and `aw.seal.hash` on the session's span |
| Your terminal | `aw run` prints it when the session ends |

An application that cares keeps the seal beside its own result. Nothing else is asked of it.

### 4. Checking

```sh
aw verify ID                    # a session on this machine
aw verify ID --seal 5bcc…       # and compare with the copy you kept
aw verify record.jsonl          # a file, from `aw events ID > record.jsonl` or the API
aw verify --all                 # every session on this machine
```

```text
$ aw verify 7K9PQ
intact: 43 events, sealed at 41
seal: 5bcc33d3…

$ aw verify 7K9PQ
CHANGED at event 17 (budget.consumed, 14:03:11): it does not fit its hash
Events 1 to 16 are intact.
```

| Exit code | Meaning |
|---|---|
| 0 | Intact, and the same as `--seal` when that is given |
| 20 | Changed |
| 21 | Cannot tell: recorded before this was built, or not ended |

Without `--seal`, it adds one line: this shows the record fits together, not that it is the one first written. People should not take it for more than it is.

### 5. A fleet

- **The worker works out the hashes,** since it writes the events first.
- **The server checks each event as it copies it,** and refuses one that does not fit. The session then ends as an error that says so, and what was copied stays.
- **From then on the server's copy counts.** A worker that changes its own record later changes nothing in Postgres.
- **A worker's line that breaks** changes nothing: the server goes on from the last event it has, and that event's hash.
- **A worker with an older `aw`** sends no hashes. Its sessions are kept as sessions from before.

## Not signed, and why

A signature would show that this service wrote the record. It needs a private key, which somebody has to guard, replace and hand to each server. It helps in one case: a person who can edit the database but cannot reach the machine, and a session whose seal nobody kept.

The copy of the seal covers more and needs no key: it also finds an owner who changes their own record. So signing is left out. It can be added over the same seal if an auditor asks for it.

## Alternatives considered

- **One hash over the whole record at the end.** Simpler, but it does not say where the change is, and a session that crashed has none.
- **One chain over all sessions.** It would also show that a whole session was deleted. But sessions run at the same time and would wait for each other, and deleting old ones would break it for good.
- **A database that only adds,** or storage that cannot be overwritten. Good, and a matter of where you run `aw`. This works on a laptop too.
- **A hash over the fields, not the line.** It would not depend on how JSON is written, but every checker would need the rules for putting the fields together.

## Security considerations

- **The agent cannot reach any of this.** The record is written outside the sandbox, as before.
- **The seal gives nothing away.** It says nothing about what is in the record.
- **An event that only we can add:** a wrong hash is never put right by `aw`. A command that mends a chain would be a command to forge one.

## Building it

1. **The chain:** the column in both databases, the hash on each event in the API and the SDKs, `aw verify`, and the server's check in a fleet.
2. **The seal:** on the session, in the webhook, in telemetry, at the end of `aw run`, and `--seal`.
3. **The files beside the record:** the hash of what the agent printed, and of a shared session's terminal recording, each in an event. Without it these two files can be changed, while the record says all is well.

Everything can be tested on one machine. No cloud is needed.

## Open questions

- **Is it right to leave signing out?** Recommended: yes.
- **Is step 3 wanted?** Recommended: yes. For somebody who asks what a participant did, the recording is the main evidence.
