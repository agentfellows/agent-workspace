# RFC 0034: Shared sessions survive a restart

- **Status:** Accepted · built
- **Created:** 2026-12-27
- **Component:** `internal/session`, `internal/controlplane`, `internal/relay`, `internal/shim`, `internal/gateway`, `internal/edge`, `internal/sandbox`, `cmd/aw`, `cmd/aw-shim`
- **Related:** [RFC 0005](0005-relay-and-joining.md) (sharing a session), [RFC 0006](0006-sandbox-network-policy.md) (the edge), [RFC 0033](0033-running-in-the-cloud.md) (sandboxes in the cloud)

## In short

Today, when `aw serve` stops, every session ends with it. Someone working with an agent in a shared session loses the agent and their place, even if `aw` was only being updated.

With this change the agent keeps running in its sandbox while `aw` is away. When `aw` starts again it finds the sandbox, takes its place beside it, and the person's page reconnects by itself.

**A picture of it.** The agent is a worker in a locked room. `aw` is the guard at the door, who holds the budget, the clock and the visitors' list. Today the room is torn down when the guard leaves. From now on the guard writes a note, locks the door and goes. The worker carries on with what is in the room, but nothing passes the door. The next guard reads the note and takes over.

## Words used here

| Word | What it is |
|---|---|
| **Sandbox** | The container the agent runs in, closed off from everything else |
| **Gateway** | The part of `aw` that model calls pass through. It holds the model key and counts the budget |
| **Edge** | A small program beside the sandbox, and the sandbox's only way out. It leads to the gateway, and to the sites the owner allowed |
| **Relay** | The part of `aw` that shows the agent's terminal in people's browsers |
| **Shim** (`aw-shim`) | A small program inside the sandbox that holds the agent's terminal, so the agent does not notice when nobody is connected |
| **Ledger** | The session's record: a list of events in a database on disk |
| **Lease** | What a browser gets when a join link is opened. It lets the same browser connect again |

## What is there already, and what is missing

The gateway, the relay and the clock are inside `aw`. The sandbox, the edge and the shim are not: they run on when `aw` is gone.

| Needed to carry on | Where it is today | After a restart |
|---|---|---|
| The agent, its terminal, its files | The sandbox | Still there |
| The events, and the budget used so far | The ledger, on disk | Still there |
| The session's settings, end time and two passwords | `aw`'s memory | **Lost** |
| The port the edge calls | `aw`'s memory | **Lost** |
| Who may connect again | `aw`'s memory | **Lost** |
| What is on the screen | `aw`'s memory, and the recording on disk | Can be rebuilt |
| The agent's exit code, once it ends | Given only to the `aw` that started it | **Lost** |

**We tested the part everything rests on** (2026-12-27, on one Mac). An agent's stand-in, printing a numbered line twice a second, was started through the shim. The program connecting `aw` to it was then killed, and three seconds later a new one connected.

| | Did it run on? | Lines missing after connecting again |
|---|---|---|
| Docker, killed at once (`kill -9`) | Yes | None |
| Docker, asked to stop (`SIGTERM`) | Yes | None |
| Apple containers, killed at once | Yes | None |
| Apple containers, asked to stop | The connecting program did not stop until the agent had ended | Not tested |

The last row is a trap, handled in [step 2](#2-letting-go).

## What happens in a restart

```text
  aw stops                                              aw starts
     │                                                      │
     ├─ writes "let go" in the record                       ├─ reads the note of each session
     ├─ disconnects from the terminal                       ├─ finds its sandbox
     ├─ closes the gateway                                  ├─ opens the gateway on the same port
     ▼                                                      ├─ adds up the budget used
  the agent runs on in its sandbox:                         ├─ joins the terminal again
  no model, and after a minute no internet ─────────────►   └─ lets browsers in
```

**What the person sees:** "Connection lost. Reconnecting…", which the page has already, and then the same terminal. No new link is needed.

**What the agent notices:** a model call that was under way fails, and so does each new one until `aw` is back. Many agents try again by themselves. We have not tested which do, or for how long, and will before this is called finished.

## Decisions

Each says what we chose, why, and what we turned down.

### Decision 1: shared sessions only, for now

**Chosen:** sessions a person joins, both while the agent runs and while the session waits for its person. That wait is up to 24 hours by default, so it is what a restart is most likely to hit.

**Why:** here a restart costs a person their work. A session that runs from a prompt can be started again by the application that asked for it.

**Not yet:** sessions run from a prompt, warm sessions (RFC 0032), AWS sandboxes (RFC 0033), and a session still being prepared. They end on a restart, as today.

### Decision 2: a service stop lets go, Ctrl-C ends

**Chosen:** `aw serve` can be told to stop in two ways, and they mean different things.

| How it is stopped | Who does that | What happens to shared sessions |
|---|---|---|
| `SIGTERM` | The system's service manager, for an update or a restart | They are let go, and picked up later |
| Ctrl-C (`SIGINT`) | A person at a terminal | They end, as today |
| It crashes or is killed | Nobody meant it | They are picked up later |

To end what a stopped `aw` left, run `aw serve --end-sessions`. It ends those sessions properly, their files and records saved, and exits.

**Why:** someone trying `aw` on a laptop and pressing Ctrl-C does not expect sandboxes to stay behind. An update must not end anyone's work.

**Turned down:** a setting for it. The two cases tell themselves apart, and a setting would be found only after the first lost session.

### Decision 3: a small private note on disk

**Chosen:** `aw` writes one file for each session, `sessions/<id>/resume.json`, when the session is ready. Only the user `aw` runs as can read it. It is deleted when the session ends.

| It holds | It never holds |
|---|---|
| The session's settings (its manifest) | **The model key.** `aw` reads it from its own settings again |
| The sandbox provider's name, and the gateway's address and port | Join links and leases themselves. Only their fingerprints are kept, which cannot be turned back into them |
| The end time, or the time to join by | |
| The session's two passwords, for the gateway and for the edge | |
| **The tokens of the application's tool services,** which are part of the manifest | |

**Why it is acceptable:** the two passwords work for this session only, and end with it. Whoever can read this file can also read `aw`'s other files.

**What to know:** the tool services' tokens belong to the application, and may be good for longer than the session. Today they are only in memory. An application should give each session a token of its own, that ends soon after it. The guide will say so, and that backups of `AW_HOME` may contain them.

**Turned down:** encrypting the file. `aw` must open it with nobody there, so the key would lie beside it.

### Decision 4: the budget is counted on the high side

**Chosen:** the ledger already has what every finished call used, so `aw` adds those up. A call that had started and has no end in the ledger was cut by a crash. Nobody knows its real cost, so we count a guess that is deliberately high: a token for every 3 bytes sent, and the longest answer the call allowed. Its price is the highest that fits: the model asked for, or one that has answered this session, whichever costs more.

**Why:** a limit an agent can pass by having `aw` crash is no limit. Counting too much costs the person a little of their budget. Counting too little costs the owner money.

**What must change:** a call's start and end are not tied together in the ledger today. Each call gets a number, and its start also records the longest answer allowed.

**After a planned stop** nothing is guessed that is not guessed today: `aw` closes the calls itself and records what each had used.

### Decision 5: while `aw` is away, the edge closes

**Chosen:** the edge calls `aw` every 10 seconds. When `aw` has not answered for one minute, the edge refuses new connections to the internet and cuts open ones. It opens again when `aw` answers.

**Why:** the model is out of reach at once, since it is reached only through `aw`. But the sites the owner allowed are reached through the edge, which runs on. Without this rule, an agent whose time ran out while `aw` was away could go on using them for as long as `aw` stayed away.

**It helps today too:** a sandbox left by an `aw` that crashed keeps its internet access now, until someone removes it.

**A fault found on the way:** the edge throws away its list of connections when it cannot deliver it. It will keep the list and send it later, so the owner's record has no hole.

### Decision 6: the clock does not stop

**Chosen:** a session ends at the time it would have ended anyway. If that time passed while `aw` was away, `aw` ends the session when it starts, as `expired`.

**Why:** the time limit is a promise to the owner. A pause would make its end unknowable.

**What stays true in between:** the agent may still compute inside its sandbox. It has no model, and after a minute no internet.

### Decision 7: no half-restored session

**Chosen:** if anything needed is missing, `aw` ends the session properly and records why. This is so when the sandbox is gone, the port is taken, the note cannot be read, or the model service the session used is no longer configured. The workspace is on the server's disk, so its files are kept as at any other end.

**Why:** a session that looks alive while a limit or its record is not is worse than one that ended.

## How it is built

### 1. Writing the note

`resume.json` is written when the sandbox is ready, and again when a link is made or opened and when the agent starts. It is written to a second file which then takes the first one's name, so a crash never leaves half a note. It carries a version number: an `aw` that does not know the version ends the session (decision 7).

**One `aw` at a time.** A running session holds a lock on a file in its folder. The system frees the lock when `aw` stops, however it stops. An `aw` takes over only sessions whose lock is free, so two of them never hold the same one.

### 2. Letting go

On `SIGTERM`, for each shared session that is ready:

1. Take no new model calls, and close those under way. What they used is recorded.
2. Record `session.detached`.
3. Disconnect from the terminal, and close the gateway and the recording.
4. Leave the sandbox, the edge, the folders and the note.

The programs that connect `aw` to the sandbox (`docker exec`, `container exec`) are started in a group of their own and killed at once, never asked to stop. The test showed why: Apple's waits for the agent when asked.

### 3. Picking up again

Before `aw serve` takes any request, for each session with a note and a free lock:

1. Take the lock, and the lock of its named workspace.
2. Ask the provider for the sandbox: `Reopen(ctx, sessionID)`, a new optional method. It says whether the sandbox and its edge both still run. Docker and Apple containers get it. A provider without it cannot have its sessions picked up.
3. Open the gateway on the same address and port. If the port is taken, try for 30 seconds. **All sessions get their ports before any new session starts,** or a new one could be given an old one's port.
4. Count the budget used (decision 4) and set the end time.
5. Join the terminal, and record `session.resumed`.
6. Let browsers in. Their leases match the saved fingerprints.

### 4. The terminal

- **While nobody is connected** the shim keeps up to 4 MB of the newest output, as it does today. Older output is lost, and that is the one possible hole in the recording.
- **The screen** is rebuilt from the end of the recording. When the owner has switched recording off, `aw` changes the terminal's size and back, which makes most agents draw their screen again.
- **The recording** goes on in the same file. A last line cut short by a crash is removed first.

### 5. The agent's end

Today the exit code goes only to the `aw` that started the agent. The shim will write it to a file beside its socket and keep the last output until someone takes it. A new command, `aw-shim wait`, returns the code. `aw` will use it always, not only after a restart, so the way back is tried in every session and not only on a bad day.

The agent could change that file. That gives it nothing: it can exit with any code it likes already.

**Images must be built again** for this. With an older image, sharing works as today and the session ends on a restart. `aw` says so in the session's log.

### 6. Cleaning up

At start, `aw serve` also ends sessions of this `AW_HOME` that have no end in the ledger, no usable note and a free lock. It removes their sandboxes and records their end as `interrupted`. So a crash no longer leaves records unfinished, and the server guide's start-up step that removes *every* sandbox goes away. That step must go, since it would remove the very sandboxes `aw` is to pick up.

It touches only sessions in its own ledger, never other sandboxes on the same machine.

### 7. What the owner sees

| Event | When | What it says |
|---|---|---|
| `session.detached` | A planned stop. There is none after a crash | Nothing more |
| `session.resumed` | `aw` is back | The time of the last event before it, and the tokens and cost that were guessed |

Both go in the ledger like any other event, so the owner sees every gap. In the API the session stays `running` throughout. While `aw` is away the API does not answer at all.

## What could go wrong

| | What happens |
|---|---|
| The whole computer restarts | Its sandboxes stop too. The sessions end properly at the next start, their files kept |
| `aw` never comes back | The agent has no model and no internet, but its sandbox stays until someone runs `aw serve --end-sessions` |
| `aw` is updated to a version that cannot read the note | The session ends, and says why |
| Another program on the server takes the port while `aw` is away | It would be sent the edge's calls, with the session's two passwords and the agent's prompts. Only a program already on the server can do this. The session ends, and the passwords with it |
| `aw run` asks for the same named workspace while `aw serve` is away | It could get it, as the lock is free. `aw run` will look for a note first, and refuse |

## Building it

One pull request each, and each leaves `main` working:

1. **Split `session.Run`** into start, watch and finish, with no change in what it does. It was one function of about 550 lines, and picking up a session needs only the last two parts. Built: `internal/session/run.go`.
2. **The edge:** closing when `aw` is away, and keeping its list of connections. Built: `internal/edge`. `aw` now answers the edge from the moment there is a sandbox. It used to begin when the agent did, so a long set-up, or a long wait for a participant, would have looked like an absence.
3. **The shim:** `aw-shim wait` and the exit code, used by every shared session. Built: `internal/shim`, `internal/session/share.go`. While the agent runs, the shim holds a lock on a file, which the system frees if the shim is killed. So whoever waits learns of that too, and does not wait for ever.
4. **The ledger and the note:** numbered calls, counting the budget again, `resume.json`, the locks. Built: `internal/gateway/recount.go`, `internal/session/note.go`. Two things the design had wrong. The last total in the ledger is not always the highest, since two calls that end together may be recorded in either order, so each call is added up. And a note that can no longer be written is removed, since an old one could let in a browser whose place another has taken.
5. **Letting go and picking up,** with Docker, then Apple containers. `--end-sessions`, the clean-up at start, the guides. Built: `internal/session/resume.go`, `internal/controlplane/pickup.go`, and `Reopen` in `internal/sandbox`. A session from before there were locks is left alone by the clean-up, since nothing says whether an `aw` still runs it. `aw serve` also used to wait a full minute to stop while someone followed a session's events; it no longer does.

**It was finished when these passed.** The restarts, the internet and the clean-up were checked on real containers of both kinds, with a browser. The time running out, the taken port, the damaged note and the missing sandbox are checked by `internal/controlplane/pickup_test.go`, with a stand-in for the container:

- A planned stop and a sudden kill: the same agent runs on, a real browser reconnects by itself, and what it typed before is still on the screen.
- The budget after a restart is never lower than what was used, with a call cut half-way included.
- The time runs out while `aw` is away: the session ends as `expired` at the next start.
- With `aw` away for over a minute, the agent reaches no allowed site. With `aw` back, it does.
- A missing sandbox, a taken port and a damaged note each end the session with a clear reason.
- A session waiting for its person can still be joined after a restart.
- Each agent we ship: whether it goes on by itself after a failed model call, written in the guide.

## Open questions

- **Is one minute right for the edge?** Shorter ends an abandoned agent's access sooner. Longer forgives a slow update.
- **Should an owner be able to say "end on a restart"** for a sensitive session? It would be a line in the manifest. Left out until someone needs it.
