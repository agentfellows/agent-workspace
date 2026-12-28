# RFC 0007: Telemetry

- **Status:** Accepted, 2026-12-28
- **Created:** 2026-12-28. Rewritten the same day: the first draft was a timeline and summary for people to read (see [Alternatives](#alternatives-considered))
- **Component:** `internal/ledger`, `internal/telemetry` (new), `internal/gateway`, `internal/session`, `internal/controlplane`, `cmd/aw`
- **Related:** [RFC 0002](0002-event-ledger.md) (the record), [RFC 0003](0003-model-gateway.md) (the gateway), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0009](../decisions/0009-participants-and-joining.md), [ADR 0012](../decisions/0012-sqlite-store.md), [M2](../milestones/m2-evidence.md)

## In short

`aw` keeps a record of each session in its database. The record is small and must never be lost: it says what was allowed, what was spent and how the session ended.

People also want to study what agents do: which tools they use, which fail, how long each step takes. That is a lot of data, it differs from one kind of agent to the next, and losing a little of it does no harm. It does not belong in the same database.

So `aw` will **publish** it, in OpenTelemetry's format, which most monitoring tools can read. The owner chooses where it goes.

```text
                      ┌──────────────── aw ─────────────────┐
 agent, in its   ───► │ gateway, edge, clock                │
 sandbox              │      │                              │
                      │      ├──► record   (kept)           │
                      │      └──► outbox   (until sent)     │
                      │              └──► publisher ────────┼──► any OpenTelemetry collector ──► Grafana, ...
                      └─────────────────────────────────────┘ or ► agent-top, on your own machine
```

`aw` depends on none of the tools on the right, and none of them depends on `aw`.

## Words used here

| Word | What it is |
|---|---|
| **Record** | The session's events in `aw`'s database, also called the ledger |
| **Telemetry** | Data sent out for study and graphs |
| **OpenTelemetry, OTLP** | A common format for telemetry, and the way it is sent |
| **Span** | One thing that took time: a name, a start, an end, some details, and the span it is part of |
| **Trace** | All the spans of one session |
| **Collector** | A program that receives telemetry and passes it on to where it is stored |
| **Outbox** | A list of what is still to be sent. An entry leaves it once it is delivered |

## Decisions

Made by the maintainer on 2026-12-28:

1. **The record has what is true for every kind of agent, and that `aw` itself enforces or measures.** Everything else is telemetry.
2. **Prompts, commands and results go in neither.**
3. **Telemetry goes out through an outbox,** to any OpenTelemetry collector.
4. **agent-top is one place to send it, and never needed.** What it lacks is asked for in its own repository.
5. **The name of a blocked host is sent,** not only a count. Without it, a graph shows that something was blocked and not what to allow.
6. **Only the number of changed files is sent,** not their names. A name can say something private, and a coding agent's changes are in its workspace or its Git history.

## What goes where

An agent that writes code changes files. One that studies sales data reads tables and may change no file at all. A fixed field for either would be wrong for the other. Both start, spend, end and obey limits.

| | Record: fixed fields, kept | Telemetry: flexible, sent |
|---|---|---|
| Start, end, outcome, limits | Yes | Yes |
| Tokens and cost of each model call | Yes | Yes |
| A blocked connection, a refused call | Yes | Yes |
| That someone joined or left a shared session | Yes | Yes |
| Which tool was asked for, when, whether it worked | No | Yes |
| How many files changed | No | Yes, for an agent that has a workspace of files |
| Prompts, commands, arguments, results, file names | **No** | **No** |

- **Blocked connections stay in the record.** `aw` enforces that rule for every agent, and it is what an audit asks about.
- **The record is not only for audits.** `aw` reads it to give a session's state, and to take over shared sessions and their spending after a restart (RFC 0034). It cannot be replaced by telemetry, which may be lost.
- **Nothing in the record changes** but one addition: labels.
- **What only the application knows,** such as rows read or answers accepted, it sends to the same collector itself. The run ID ties the two together. `aw` needs no way to pass it on.

A headless session's prompt and output are files in the session's folder today, for `aw serve` to return. That stays, and neither is sent.

## Design

### 1. Tying it together: labels

An application has its own name for a piece of work, such as a run ID. It cannot give it to `aw` today, so nothing in `aw`'s data points back to it.

```json
POST /v1/sessions
{"manifest": "…", "prompt": "…", "labels": {"run_id": "run-81"}}
```

- `aw run --label run_id=run-81` does the same.
- At most 16. A key is up to 40 lowercase letters, digits, `_`, `.` or `-`, and a value up to 200 characters.
- They are written in `session.created`, returned with the session, and put on every span as `aw.label.run_id`.
- They are opaque to `aw`, and never reach the sandbox. No names or emails: ADR 0009 holds here too, and the API's documentation says so.

### 2. The outbox

One new table in `aw.db`:

| Column | What it holds |
|---|---|
| `id` | The order of sending |
| `session_id` | The session |
| `seq` | For an event of the record: which one. The event itself is not copied |
| `time`, `type`, `data` | For what is telemetry only: the thing itself |

- **An event and its place in the outbox are written together,** in one transaction. So a crash cannot leave an event in the record that is never sent. It is one more row in a write that already happens.
- **Telemetry alone is written on a best effort.** If that fails, the session goes on. If the record fails, the session stops, as today.
- **An entry is deleted once delivered.** The record is untouched.
- **At most 100,000 entries.** When a collector is away for long, the oldest go first. `aw` logs how many were dropped, and says so on the next span it sends. The record still has its part.
- **With no address set, nothing is written to it.**

### 3. The publisher

One loop in `aw serve`, beside the sessions and never in their way.

- It takes entries in order, makes spans of them, and posts them. It waits longer after each failure, up to 5 minutes.
- **Delivered at least once.** After a crash, a span may be sent twice. Its ID is worked out from the session and the event, so the copy has the same ID, and a receiver can drop it. agent-top does.
- **A span is sent once, when it has ended.** A session of two hours shows its model calls as they end, and its own span last.
- A collector that says "try again" is tried again. One that refuses the data as wrong loses that batch, with a line in the log. Otherwise one bad entry would hold up the rest for ever.
- **`aw run`** sends what it has when the session ends, for at most 2 seconds. What is left goes out with the next `aw`.
- **One publisher at a time.** Several `aw` may share one database, so the publisher holds a file lock.

`aw` writes the format itself, as JSON over HTTP. It is a small, stable format, and both collectors and agent-top take it. OpenTelemetry's own Go library would bring many packages, and keeps what is unsent in memory, which the outbox is there to avoid.

### 4. What a session looks like

```text
session                                                        0s ─────────────── 10s
└─ invoke_agent claude-code                                    0s ────────────── 9s
   ├─ chat claude-sonnet-5        1,500 tokens in, 200 out        1s ── 4s
   ├─ execute_tool Bash           failed                                4s ─ 6s
   └─ network.blocked             example.com                             5s
```

| Span | From | Details |
|---|---|---|
| `session` | `session.created` to `session.ended` | `aw.outcome`, `aw.cost_usd`, `aw.sandbox`, counts of blocked and refused |
| `invoke_agent <harness>` | A turn. A session that is not warm has one | `gen_ai.agent.name` |
| `chat <model>` | `model.request` to `budget.consumed` | Provider, model, tokens, `aw.cost_usd` |
| `execute_tool <tool>` | See below | `gen_ai.tool.name`, `aw.tool.worked` |
| `network.blocked`, `gateway.rejected`, ... | The event, with no length | `server.address`, the reason |

- **Names are OpenTelemetry's own** where it has them (`gen_ai.…`, `server.address`), so that tools which know nothing of `aw` can draw a session. The rest start with `aw.`.
- **Every span has** the session's ID (`gen_ai.conversation.id`) and the labels. Each batch names the `aw` it came from (`service.instance.id`): a random ID made once for each `AW_HOME`.
- **A trace's ID is made from both.** A session's ID had five characters when this was built, which is not enough to tell sessions of many machines apart. Since RFC 0035 it has 16, and older sessions keep theirs.
- **Moments are spans with no length, not logs.** OpenTelemetry would have them as logs. But agent-top answers a log with "ok" and does not store it, and other tools keep logs away from traces. One kind of data is also less to build.
- **Tokens include those read from the cache,** as OpenTelemetry counts them. The record counts them apart.

### 5. Tool calls

The gateway already reads each answer from the model as it passes, to count tokens. It will note the tool calls in it too: only the name, and the ID that ties a call to its result. In the next request it looks for that result, and whether it says that the call failed.

- **Its time is an estimate:** from the end of the model's answer to the request that brings the result. Calls made side by side all seem to end together.
- **`aw.tool.worked` is `yes`, `no` or `unknown`,** and silence is never a success. Five agents were tested ([`bench/timeline-traffic`](../../bench/timeline-traffic/README.md)): Claude Code, pi and Kodelet report a failure in a field of its own, goose only in the text, and OpenCode not at all.
- **The result comes from the sandbox, which could lie.** That the model asked for a call is certain, since it comes from the provider. That it ran, and how it went, is only what the sandbox said. That is good enough to study agents and not to prove anything, which is one more reason to keep it out of the record.
- **Arguments and results are not kept,** not even for a moment longer than it takes to read past them.
- **A tool's name** is cut at 100 characters.
- **A reply the gateway cannot read** passes on and is charged as today, with no tool spans.

### 6. Setting it up

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
aw serve
```

These are OpenTelemetry's own names, so an owner who runs a collector knows them already: also `OTEL_EXPORTER_OTLP_HEADERS`, for a collector that needs a key, and `OTEL_RESOURCE_ATTRIBUTES`. **Without an address nothing is sent.** `aw` prints the address when it starts. The sandbox gets none of these settings.

| You want | Send it to |
|---|---|
| To look at sessions on your own machine | `agent-top serve --listen 127.0.0.1:4318` |
| Graphs for a team, or many machines | An OpenTelemetry collector, and what you have behind it |
| Both | A collector, which can send to several places |

## agent-top

agent-top is a viewer of agent sessions on one machine. It already accepts spans, keeps only details it knows, and stores them in SQLite. We sent it an invented session ([`bench/otlp-receiver`](../../bench/otlp-receiver/README.md)):

- **Works today:** model calls, tokens, tool calls and failures, and that a connection was blocked. A span sent twice is stored once.
- **Dropped today:** the outcome, the cost `aw` charged, the host that was blocked, and the labels.

Keeping those is a feature request for agent-top. Nothing here waits for it. Studying and judging sessions is work for agent-top or another tool on top of the data, not for `aw`.

It suits one machine: its listener has no password and is meant for `127.0.0.1`. A fleet needs a collector.

## Alternatives considered

- **A timeline and summary in `aw`,** the first draft of this RFC. It would make `aw` a viewer as well, with screens and an API to look after, when tools for that exist. It also meant keeping what was said. Set aside by the maintainer.
- **All of it in the database.** Simple to ask questions of, but it grows without end, and the shape of the data differs from agent to agent.
- **Send it directly, with no outbox.** Less to build. But what is unsent when `aw` stops is lost, and a slow collector fills the memory.
- **Let the harness send it.** Some can. It would come from inside the sandbox, where it can be faked, need a way out of the sandbox, and exist only for some agents.
- **agent-top reading `aw`'s database.** It would tie the two together by a format that is ours to change.
- **A message queue,** such as Kafka or NATS. One more thing to run. A collector can feed one.
- **RocksDB for the outbox.** It takes far more writes than we have, but only one process can write to it, it needs C++ in the build, and it could not share a transaction with the record.

## Security considerations

- **What leaves the machine** is names, numbers and times. No content, no keys, no session token. The address and headers of the collector are never logged beyond the address's host.
- **A blocked host's name is chosen by the agent,** and could be used to carry something out, such as a secret as part of a name. It goes to the owner's own collector, not to that host. It is cut at 253 characters, the longest a name can be.
- **A sandbox can invent tool calls** by calling the gateway itself. It cannot change the record.
- **A flood** is held by the outbox's limit. The session that floods can push out others' telemetry, but not their record.
- **Use `https`** for a collector on another machine. `aw` warns when it is `http` and the address is not this machine's.

## Building it

Each step is a pull request that is useful by itself.

1. **The outbox and the publisher,** for what the record has already: sessions, turns, model calls, blocked and refused.
2. **Labels,** in the API, the SDKs and `aw run`.
3. **Tool calls,** read in the gateway.
4. **How many files changed,** counted by comparing the workspace before and after. Counts only.

## Not covered

- **A fleet:** many machines run by one server. It has an RFC of its own ([0035](0035-a-fleet-of-workers.md)), with how much room a machine has, which would be the first real use for metrics. It must also give sessions longer IDs.
- **The record on a server's database** (ADR 0012), which a fleet needs and this does not.
- **How long the record is kept,** and showing that it has not been changed (RFC 0002).

## Implementation status

All four steps are built. Step 1 is the outbox in `internal/ledger/outbox.go`, the publisher and the spans in `internal/telemetry`. Step 2 is labels, in the API, both SDKs and `aw run --label`. Step 3 is tool calls, in `internal/gateway/toolcalls.go`. Step 4 is the count of changed files, in `internal/session/files.go`.

- **Checked with real agents** in Docker and a stand-in model: Claude Code to OpenTelemetry's own collector (0.167.0), OpenCode to agent-top, and goose to a collector that was away, whose session went out with the next `aw`. The prompt was in none of what arrived.
- **Tool calls checked** with all five agents in Docker: each one's calls arrived, and `aw.tool.worked` was what `bench/timeline-traffic` had found for that agent. A call whose result never comes is sent as `unknown` when the turn ends. Tools that the provider runs itself, such as its web search, are not noted.
- **Changed files** are a `files.changed` span in each turn, with `aw.files.added`, `aw.files.changed` and `aw.files.removed`. A file has changed when its size or its time has. Git's own folder is left out. There is no count for a workspace of more than 50,000 files, for one that did not come back whole, or for a shared session that another `aw` picked up.
- **`gen_ai.provider.name` is always `anthropic`,** the format the gateway speaks, also when `--upstream` names another provider that speaks it.
- **A collector that answers 401, 403 or 404** is tried again too: a wrong key or address is the owner's to put right, and the data is good.
- **Also read:** `OTEL_SERVICE_NAME`, `OTEL_SDK_DISABLED`, `OTEL_TRACES_EXPORTER=none`, and the settings for traces alone (`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, `..._HEADERS`). When they ask for gRPC, `aw` says that it does not speak it, and sends nothing.

The measurements in [`bench/timeline-traffic`](../../bench/timeline-traffic/README.md) and [`bench/otlp-receiver`](../../bench/otlp-receiver/README.md) are done.
