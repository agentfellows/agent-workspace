# RFC 0035: A fleet of workers

- **Status:** Accepted, 2026-12-28
- **Created:** 2026-12-28
- **Component:** `internal/fleet` (new), `internal/controlplane`, `internal/ledger`, `internal/session`, `internal/edge`, `cmd/aw`
- **Related:** [RFC 0004](0004-platform-api-and-sdks.md) (the API), [RFC 0007](0007-telemetry.md) (telemetry), [RFC 0015](0015-idempotent-session-creation.md) (asking twice starts one session), [RFC 0033](0033-running-in-the-cloud.md) (the cloud), [RFC 0034](0034-shared-sessions-survive-a-restart.md) (restarts), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0012](../decisions/0012-sqlite-store.md), [M4](../milestones/m4-fleet.md)

## In short

`aw serve` runs sessions on one machine. When that machine is full, an application has to run several and choose between them itself.

This design adds a **server** that does it. Other machines, the **workers**, connect out to the server and keep that line open. The server sends sessions down the line. So a worker needs no open port and no fixed address: it can sit behind a home router or in a private network.

One machine still works exactly as today, with no server and no Postgres.

```text
 application ──► server ◄──────────── worker 1   (calls out, and keeps the line open)
                 │  ▲                 └─ gateway ─► sandboxes
                 │  └──────────────── worker 2
                 ▼                    └─ gateway ─► sandboxes
              Postgres
```

## The parts

| Part | What it is | What it does | What it must not do |
|---|---|---|---|
| Server | `aw fleet start`, with Postgres | Answers the API, picks a worker, keeps every session's record | Run an agent |
| Worker | A machine running `aw worker start` | Makes sandboxes. Its gateway enforces budget, time and network | Accept calls from outside |
| Sandbox | A container or small virtual machine | Holds one agent and its files | Reach the server, or hold any fleet key |
| Agent | Claude Code, OpenCode, goose and others | The work | Know that a fleet exists |

The gateway stays on the worker, beside the sandbox. So the limits hold even when the server is away.

## Patterns it follows

None of this is new. Each part follows a tool that many people already run:

| Known tool | What it does | What we take from it |
|---|---|---|
| [GitHub self-hosted runners](https://docs.github.com/en/actions/reference/runners/self-hosted-runners) | The runner reaches GitHub over outgoing HTTPS | Workers connect out. A machine is added with one command |
| [Buildkite agents](https://buildkite.com/docs/agent/self-hosted/tokens) | A registration token is swapped for a session token | The code used to join is never the key used for daily work |
| [Cloudflare Tunnel](https://developers.cloudflare.com/tunnel/) | Opens outgoing connections only, then carries traffic both ways | Ordinary HTTP requests travel back down the worker's line |
| [Kubernetes nodes](https://kubernetes.io/docs/concepts/architecture/nodes/) | Nodes send heartbeats, and can be marked to take no new work | Heartbeats, and draining before a machine is turned off |
| [Temporal workers](https://docs.temporal.io/task-queue) | Tasks wait in a queue until a worker is free | Sessions wait in the database when every worker is full |

## Design

### 1. The commands

```sh
# on the server
aw fleet start --database postgres://...
aw fleet join-code

# on each worker
aw worker join https://fleet.example.com CODE
aw worker start --slots 8 --label region=eu

# later, on the server
aw fleet workers
aw fleet drain worker-2    # no new sessions; aw fleet resume undoes it
aw fleet remove worker-2   # its key stops working at once
```

A **slot** is room for one session.

### 2. The line

The worker opens one encrypted WebSocket to the server. Inside it runs HTTP/2 **with the roles swapped**: the server asks, and the worker answers. HTTP/2 lets hundreds of requests share a line without waiting for each other.

- **The worker answers with the API `aw serve` has today:** start a session, follow its events, read its output, stop it. There is no second protocol to design, and no request that means "run any command on this machine".
- **A shared terminal gets a line of its own.** The server asks the worker to open a second connection for it. Typing then never waits behind other traffic.
- **This is the riskiest part,** since all else depends on it. So it is tried first (step 1).

### 3. Joining

1. The owner asks the server for a code. It works once, for 15 minutes.
2. The worker makes a key pair. The private half never leaves it.
3. It sends the code and the public half. The server keeps that half and gives the worker an ID.
4. From then on, the worker signs a random challenge each time it connects.

### 4. What a worker says about itself

```json
{"worker": "wk_7f3a", "generation": 12, "version": "0.9.0",
 "sandbox": "docker", "runtime": "runsc", "arch": "arm64",
 "slots": 8, "free": 3, "draining": false,
 "labels": {"region": "eu"}, "sessions": ["...", "..."]}
```

The server asks for this down the line every 10 seconds. It keeps it in memory, and writes to the database only when a worker connects. `generation` goes up with each connection, so an old line that wakes up late is ignored.

### 5. A session, from request to end

1. **Ask.** An application sends the same `POST /v1/sessions` as today, to the server.
2. **Save.** The server checks the session file, gives the session its ID, and saves it as `queued`.
3. **Choose.** It looks for workers that are online, are not draining, have a free slot and match what the session needs. A session with a kept workspace goes to the worker that has those files. Among the rest, the one with the most free slots wins.
4. **Reserve.** It takes the slot, and marks the session as placed in the database. Two sessions cannot take the same slot.
5. **Send.** The request goes down the line, with the session's ID as its `Idempotency-Key`. If the line drops halfway, the server asks again, and the worker starts it only once.
6. **Run.** The worker makes the sandbox and enforces the limits. It has the last word: if it is full after all, it refuses, and the server picks again.
7. **Copy the record.** The worker writes each event to its own disk first. The server follows and copies it. After a break it asks for everything after the last number it has.
8. **Free the slot** when the session ends, and give it to the next in the queue.

### 6. The database

| Table | Main columns | Why |
|---|---|---|
| `workers` | ID, name, public key, draining, generation, when it last connected and what it then said about itself | Who is in the fleet, and who may connect |
| `join_codes` | hash of the code, when it expires | A code works once: a used one is removed |
| `sessions` | ID, state, worker, workspace, labels, when made, the request until a worker has it, how it ended | The queue, and where each session runs |
| `events` | session, number, time, type, data | The record. Session and number together are unique, so copying twice changes nothing |
| `session_keys` | key, session, fingerprint | A repeated request returns the first session |

The queue is the rows in `sessions`. While there is one server, it chooses in memory and the rows are there for the next one. Several servers would take them with Postgres' `FOR UPDATE SKIP LOCKED`. No Kafka or Redis is needed at this size.

**Why Postgres.** The server's own disk may go away with its container, so what the fleet knows is kept outside it. It also leaves room for several servers later. One machine does not need it, and keeps SQLite.

**A database of its own.** The fleet's tables have common names, such as `sessions`, and change with its version. An application that has a Postgres server can use the same one, with a separate database and login for the fleet. It never reads those tables: it uses the API, and keeps the session's ID.

**The copy is the same as the original.** The payload is kept as `json`, which stays as it was written, and not as `jsonb`, which does not. Events are timed to the microsecond, which is what Postgres can hold.

Telemetry is not here. Each worker sends it straight to the owner's collector (RFC 0007).

### 7. When something breaks

| What breaks | Running sessions | What the fleet does |
|---|---|---|
| A line drops for a moment | Carry on | The worker connects again, waiting longer after each try. The server asks for the events it missed |
| A worker is silent for 30 seconds | Carry on, if the machine is alive | No new sessions go to it |
| A worker is silent for 5 minutes | Counted as lost | The sessions end as an error that says why. They are not started again, since running a task twice may do its work twice |
| A lost worker comes back | Are told to stop | Its late events are still copied, so the cost is right |
| The server restarts | Carry on, but model calls that go through it fail meanwhile | Workers connect again. Waiting sessions are still in Postgres |
| A worker restarts | Shared sessions survive. Others end | As one machine does today (RFC 0034) |
| Postgres is away | Carry on | No new sessions. Workers keep their events until it is back |

The numbers are defaults.

### 8. What was decided

| Question | Decision | What it costs |
|---|---|---|
| Where is the model key? | On the server. Workers call the model through it | Model calls stop while the server is away. An owner may give a worker a key of its own instead |
| Where does the fleet live? | In this project, so that it stands alone | An application that chooses hosts itself has two ways to do it until it moves over |
| How long are session IDs? | 16 characters everywhere, and commands accept the first few | Longer links and logs. Today's five can clash across machines |
| Who may use the fleet's API? | One key at first, as today | Separate customers wait for tenants (M3) |

### 9. Where workers run

| Where | How it looks | State |
|---|---|---|
| One machine | `aw run` or `aw serve`. No fleet, no Postgres | Works |
| Docker on many machines | One worker on each | Sandboxes work. The rest is this design |
| Kubernetes | Workers run as Pods. Later, perhaps a Pod for each session | The first needs a privileged Pod. The second is not designed |
| AWS Lambda | One small worker starts a small virtual machine for each session | Built (RFC 0033), and not yet checked on AWS itself |
| Mac | One worker, with Apple's containers | Sandboxes work |

**Starting and stopping machines is left to other tools.** The server publishes two numbers: sessions waiting and slots free. A cloud's autoscaler, Kubernetes or the application acts on them. A new machine only has to join.

## Alternatives considered

- **The server calls the workers.** Simpler to write. But each worker then needs an open port, an address the server can reach and a certificate, and an open port is one more way in.
- **Workers ask for work every few seconds.** The simplest of all, and enough for starting sessions. But following events, stopping a session and typing in a terminal all need the server to reach the worker at once.
- **gRPC streams for the line.** They would need a second protocol beside the API that exists.
- **A private network, such as Tailscale.** One more thing to install and trust on every machine, and it opens far more than one API.
- **Only on Kubernetes.** It would choose machines and restart them for us. But a fleet of two laptops would need a cluster.
- **A message queue, such as Kafka.** One more thing to run, for a queue that a table can hold.

## Security considerations

| If this is broken into | An attacker could | What limits it |
|---|---|---|
| A sandbox | Use up its session's budget and reach its allowed hosts | It holds no fleet key. Its way out always refuses the server's address, even if a session file allows it |
| A worker | See and change the sessions on it, and invent their records | It can write only to sessions placed on it. Once removed, its key stops working at once. The model key is not there, unless the owner put one there |
| The server | Start and stop sessions on every worker, and read all records | Workers accept only the session API and run everything in sandboxes. Each keeps upper limits of its own. This is the part to protect most |
| The database | Read the records | It has public keys and hashes of codes, nothing a false worker could connect with |
| The network between | Nothing useful | Encrypted connections only. The worker checks the server's certificate |

**Not solved:** whoever owns a worker can see what runs on it. A fleet is for machines the owner trusts. Letting strangers add machines would be a different design.

## Building it

After telemetry (RFC 0007). Each step is a pull request, or a few, and is useful by itself.

1. **A trial of the line:** 200 sessions followed over one swapped line, with cuts and a slow network. If it does not hold, the design changes before anything is built on it.
2. **A better worker:** `aw serve` says how many slots are free, refuses when full, and drains.
3. **The record in Postgres,** beside SQLite, and longer session IDs.
4. **The server and the line:** joining, connecting, passing requests on, copying the record.
5. **Placement:** the queue, choosing, silent and lost workers.
6. **Terminals and model calls** through the server.
7. **Guides:** Docker on many machines, Kubernetes, AWS.

## Not covered

Several servers sharing the load, moving a running session to another worker, and starting machines. One server and Postgres come first.

## Implementation status

Step 1, the trial of the line, is done, and the line holds ([`bench/fleet-line`](../../bench/fleet-line/README.md)). 200 sessions over one connection were as quick as with the server calling the worker, on a near network. No event was lost, repeated or out of order through ten cuts, and a line gone silent was replaced in 4 seconds. A large answer on a slow line delayed the others by about 2 seconds. Now at most 128 KB of one answer is on its way at once, and it delays them by half a second.

Step 2, a better worker, is built: `aw serve --slots`, `GET` and `PUT /v1/capacity`, and refusals with `full` and `draining` ([the service API](../service-api.md#how-much-room-there-is)).

Step 3 is built. The record in Postgres is `internal/fleet`'s store, which copies a session's events and passes over those it has.

Session IDs have 16 characters. `aw watch` and `aw events` take the first few, when only one session has them. Sessions from before keep their short IDs.

Step 4, the server and the line, is built. Joining: `aw fleet start`, `join-code`, `workers`, `drain`, `resume` and `remove`, and `aw worker join` and `start`.

- **Two workers with one identity,** as when a disk is copied: the newest stays, and the other stops and says why.
- **A removed worker** stops and ends its sessions, since nobody could reach them.
- **A certificate no public authority signed:** `aw worker join --root-cert`, and `AW_FLEET_ROOT_CERT` for `aw fleet`'s commands.
- **The database's password** is best given in `AW_DATABASE_URL`. Other users of the machine can see a command's flags.

Sessions go through the server, which answers the same API as `aw serve`:

- **No sandbox reaches the server,** even when a session file allows it: by its name, or by another name for the same address. When the server shares its address with other sites, as behind some hosting services, those sites are refused too.
- **What a session did is read from the copy,** so it is there when the worker is not. What the agent printed stays on the worker. While that is not connected, asking for it is answered with `503 unavailable`.
- **What acts on a session** (a turn, ending, revoking) goes to its worker. The copy is brought up to date before the server answers, so the caller then finds the result there.
- **The prompt** is in the database only until the worker has the session.
- **A lost answer starts no second session,** and sessions go on when the server is replaced. Tested with lines cut every 150 milliseconds.

Step 5, placement, is built:

- **Sessions wait when no worker has room,** as `queued`, the oldest first. One that no worker can take now does not hold up those behind it. At most 1000 wait (`aw fleet start --queue`); more are refused as `full`. A waiting session can be revoked.
- **`needs`** in the request are labels the worker must have, such as `{"region": "eu"}`.
- **`GET /v1/capacity`** has the two numbers for starting and stopping machines: `waiting` and `free`.
- **A worker away for 5 minutes is lost.** Its sessions end as an error that says so. When it comes back, it is told to stop them, and the rest of their record is copied. What callers were told stays, with the right cost.
- **A request that is wrong in a way only a worker can tell,** such as one that names an upstream it does not have, is refused at once when a worker has room. A session that waited ends as an error instead.

Step 6 is built. Model calls:

- **The key is on the server only.** Start it with `AW_UPSTREAM_API_KEY`, or with upstream profiles (RFC 0010). Workers need none.
- **A worker calls the model through the server,** which adds the key. The worker signs each call with the key it joined with. The server accepts it only for a session that is on that worker and not over, so a removed worker, or a lost one, can spend nothing more.
- **Budgets and counting stay on the worker,** in the session's gateway, as on one machine.
- **A worker may have a key of its own,** for an upstream with the same name as the server's. Its calls then go straight to the provider, and carry on while the server is away.
- **Clocks matter.** A call is refused when the worker's clock is more than 5 minutes off.
- **With no key on either,** the session is refused, and the answer says which setting is missing.

Terminals:

- **Links lead to the server,** and work as on one machine: the same page, links and rules. `--public-url` and `--embed-origin` are flags of `aw fleet start`. The server checks which site a page is from.
- **Each terminal has a line of its own,** at most 150 for a session. The worker opens it when the server asks, and proves again who it is.
- **A broken connection is not the end.** When the worker's or the server's connection breaks, the page connects again, to the same agent. It waits up to 10 seconds for a worker that is not there.
- **A session that waits in the queue has no link yet.** Asking for one answers `503 unavailable`, with `Retry-After`, until a worker has it.

The rest is not built.

Step 7, [the guide](../fleet.md), is written, for machines with Docker, Kubernetes and AWS. `deploy/kubernetes` has the set-up, and a script that runs it in a throwaway cluster. It ran on rented machines and on EKS on 2026-12-28 ([what was checked](../fleet.md#how-this-page-was-checked)).
