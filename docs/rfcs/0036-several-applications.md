# RFC 0036: Several applications on one service

- **Status:** Implemented. Accepted and built on 2026-12-28
- **Created:** 2026-12-28
- **Component:** `internal/controlplane`, `internal/fleet`, `internal/ledger`, `internal/apihttp`, `cmd/aw`, `sdk/`
- **Related:** [RFC 0004](0004-platform-api-and-sdks.md) (the API; this replaces its "later slices"), [RFC 0007](0007-telemetry.md) (labels), [RFC 0010](0010-upstream-credentials.md) (model keys), [RFC 0015](0015-idempotent-session-creation.md) (asking twice), [RFC 0035](0035-a-fleet-of-workers.md) (the fleet), [ADR 0009](../decisions/0009-participants-and-joining.md), [M3](../milestones/m3-public-api.md)

## In short

Today the service has one key. Whoever holds it sees every session, may start as many as fit, and spends without a limit of its own.

This design lets one service, a single `aw serve` or a fleet, be shared by several **applications**. Each has its own key, sees only its own sessions, has a monthly spending cap, can read what it used, and is told when a session ends.

```text
 training site ──key A──►┌─────────────┐   sees its own sessions only
                         │  aw serve   │   may spend $200 a month
 support tool ──key B───►│  or a fleet │   sees its own sessions only
                         └──────┬──────┘   may spend $50 a month
                                │
                                └── "session.ended", signed ──► the application's own address
```

A service with one key goes on exactly as today.

## Words used here

| Word | What it is |
|---|---|
| **Owner** | Who runs the service. Holds today's key, `AW_API_KEY`, and may do everything |
| **Application** | A program that uses the service with a key of its own. RFC 0004 called it a tenant |
| **Spending cap** | The most an application's sessions may cost in a calendar month |
| **Webhook** | A message the service sends to an address of the application when something happens |

An application's own customers are not known to `aw`. The application marks its sessions with a label, such as `customer=c-81`, and can add up usage by it.

## Patterns it follows

| Known tool | What we take from it |
|---|---|
| [Stripe API keys](https://docs.stripe.com/keys) | A key is shown when it is made. Two can work at once, so that one can be replaced with no break |
| Card holds at a hotel | The most a session may cost is set aside when it starts, and what it did not use is given back |
| [Standard Webhooks](https://www.standardwebhooks.com/) | The headers, the signature and the times to try again. Libraries to check it exist for most languages |
| The transactional outbox, as in RFC 0007 | A message is stored with the event it is about, so a crash cannot lose it |

## Design

### 1. Applications and their keys

```sh
aw app add training-site --cap 200 --sessions 10     # prints its key, once
aw app list
aw app set training-site --cap 300
aw app new-key training-site                         # a second key; both work
aw app drop-key training-site 1                      # the first stops working
aw app remove training-site                          # its keys stop, and its sessions end
```

- These call the API under `/v1/apps`, with the owner's key. They work the same on one machine and on a fleet's server.
- A key is 32 random bytes. Only its SHA-256 is stored, so a stolen database holds no key that works.
- `--sessions` is how many it may have at once, waiting ones included. Without it, one application could fill the whole queue. One more is refused as `full`.
- `--upstream` names the model keys it may use, by their profile in `upstreams.toml`. Without it, it has the default one.
- **The record stays** when an application is removed. The owner can still read it.

### 2. Each sees only its own

- `session.created` says which application asked. So does every span sent as telemetry, as `aw.app`.
- **A session of another application answers `404`,** the same as one that does not exist. That holds for reading, following, output, recordings, turns, links and stopping.
- **Named workspaces and idempotency keys** belong to an application. Two may use the same name and never meet.
- **Only the owner** may add applications, manage workers or drain the service.
- What exists today belongs to the owner.

The check is made in one place, before any handler. A test calls every address of the API with the wrong application's key, and fails when a new address is added without the check.

**On a fleet,** the server does all of this. A worker has no list of them. With each session it is told the application's name, for the record and to keep named workspaces apart.

### 3. The spending cap

**A session's budget is set aside when it starts.** It starts only when this holds:

```text
spent this month  +  what running and waiting sessions may still spend  +  this one's budget  ≤  the cap
```

An example, with a cap of $200:

| | |
|---|---|
| Spent this month | $180 |
| Two sessions run, and may still spend | $12 |
| A new one with a budget of $5 | $197 in all: it starts |
| Another with a budget of $5 | $202: refused, as `spend_cap` |

When a session ends, what it did not use is free again.

- **The limit is held by what exists.** The gateway already stops each session at its budget, outside the sandbox. If the budgets fit under the cap, so does the spending. It works the same on a fleet, also while a worker is cut off from the server.
- **It can go over by a little:** a model call that is under way when a budget runs out is finished, as today.
- **So an application with a cap must give each session `budget.cost_usd`.** Without one the session is refused, and the answer says so. A turn of a warm session sets aside its own.
- **A budget far above what sessions use** makes the cap refuse too early. The answer names the three numbers, so that this can be seen.
- **The month** is the calendar month in UTC.
- **Costs come from `aw`'s own price table,** and can differ from the provider's bill.

### 4. Usage

```text
GET /v1/usage?from=2026-12-01&to=2027-01-01&group_by=day
GET /v1/usage?from=…&to=…&group_by=label:customer
```

It gives sessions, tokens and cost, by `day`, `model` or a label. An application gets its own. The owner gets all, and may also group by `app`.

The numbers are added to a small table in the same write as the `budget.consumed` event they come from. So they agree with the record, and an event that a fleet copies twice is counted once. Sessions from before this change are added when the database is upgraded.

### 5. Webhooks

```sh
aw app set training-site --webhook https://training.example.com/aw    # prints the secret, once
```

| Message | When |
|---|---|
| `session.started` | It has a sandbox, and its clock runs. It may have waited before |
| `session.idle` | A turn of a warm session is over |
| `session.ended` | It is over, with the outcome |

```json
{"type": "session.ended", "timestamp": "2026-12-28T19:44:50Z",
 "data": {"id": "…", "status": "ended", "outcome": "completed", "labels": {"customer": "c-81"}, "totals": {"tokens": 1500, "cost_usd": 0.02}}}
```

- **`data` is the session,** as `GET /v1/sessions/{id}` gives it. It never holds the prompt or what the agent wrote.
- **Signed** as Standard Webhooks says: `webhook-id`, `webhook-timestamp`, and `webhook-signature` with HMAC-SHA256.
- **Sent at least once,** and not always in order. The same message has the same ID each time.
- **Tried again** after 5 seconds, 5 minutes, 30 minutes and then hours apart, for three days. After that it is dropped, with a line in the log. The session is still there to read.
- **The address is set by the owner,** must be `https` unless it is this machine, and redirects are not followed. So an application cannot make the service call into a private network.
- **On a fleet,** the server sends them.

### 6. SDKs and an example

- **An OpenAPI file** describes the whole API. A test compares it with the server's addresses, so it cannot fall behind. Other languages can make a client from it.
- **SDKs for servers in TypeScript and Python,** beside those for Go and Rust. All four get a function that checks a webhook.
- **A sample application** in `examples/`, which uses only the public API: it starts a session, shows its terminal in a page, and shows the result when the webhook comes.

## What is left out, and why

M3 as first written has more. These are left out on purpose:

- **Templates stored in the service.** A template is a session file with a version. An application already keeps such files, with versions, in its own repository. Storing them here too means more addresses, more to back up and a second place to look. Instead, `session.created` gets the SHA-256 of the session file, which proves that two sessions had the same rules.
- **Model keys sent over the API.** They would have to be stored encrypted, with a master key to guard and replace. The owner names them in `upstreams.toml`, as today. This is right while the owner sets up each application. A service where strangers sign up by themselves needs more, and its own design.
- **People, roles and sign-in.** They belong to applications (ADR 0009).
- **Codes to join by SSH.** They stay with sharing, in issue #22.

## Alternatives considered

- **One `aw serve` for each application.** It works today, and separates them best. But each needs a machine or a port, they cannot share a fleet, and nothing adds up the spending. It is still right for applications that must not share anything.
- **Check the cap at each model call.** It would let more sessions start. But on a fleet the spending is known on the worker first and on the server a moment later, so many sessions at once could pass the cap together. Setting money aside has no such gap.
- **Keys that carry their own rights, such as JWTs.** Nothing to look up, but a stolen one works until it expires.
- **A message queue for webhooks.** One more thing to run.

## Security considerations

- **Applications share the machines.** What keeps their sessions apart is the sandbox. Where applications do not trust each other, give sandboxes a kernel of their own (RFC 0026), or separate services.
- **A leaked application key** can start sessions up to its cap, and read its own sessions. It cannot see others, change its cap or reach the workers.
- **The webhook secret** must be stored readable, since the service signs with it. Someone who has the database can forge messages to that application, and no more.
- **Whoever holds the owner's key** can do everything, as today. Applications should not get it.

## Steps

Each is a pull request of its own, on one machine and on a fleet at once.

1. Applications, keys, and each seeing only its own.
2. Usage and the spending cap.
3. Webhooks.
4. The OpenAPI file, and the TypeScript and Python SDKs.
5. The sample application, and a page that explains all of it.

## Decisions

Made by the maintainer on 2026-12-28:

1. No templates in the service.
2. The cap sets each session's budget aside at the start.
3. Only the owner adds applications and model keys, by command.
4. SDKs in TypeScript and Python both, without waiting for someone to ask.

## Implementation status

**Step 1, applications and their keys, is built**, on one machine and on a fleet. What was settled while building it:

- **An address of the API is the owner's unless it says otherwise.** Each is added with who may call it, and the check runs before its handler. One test runs the same scenario against `aw serve` and a real fleet, and calls every address with the wrong application's key.
- **A name is not used twice,** also after the application was removed. A new one with the old name would see the old one's sessions.
- **An application has at most two keys.** One is replaced by adding a second, moving to it, and dropping the first.
- **`GET /v1/capacity` answers an application about itself:** its own sessions, and how many more it may start.
- **A worker from before this step refuses an application's sessions,** because it does not know the field with the name. It would otherwise mix their named workspaces. So update the workers with the server.
- **A session that is running when its application is removed ends as `revoked`,** also when its worker is away at that moment: the server goes on until it is over. A shared session whose application was removed while `aw serve` was stopped ends as `interrupted`.

**Step 2, usage and the spending cap, is built** too, and `session.created` has the SHA-256 of the session file as `manifest_sha256`. What was settled:

- **A budget is held under its session's ID** from the check until the session is on record, and counted once. So many requests at once start exactly as many sessions as fit.
- **What a session may still spend is read from its record,** so a restart changes nothing. An idle warm session sets nothing aside: its next turn does.
- **On a fleet, a session given up because its worker is away keeps its budget set aside** until the worker is back or taken out of the fleet. It may be running there.
- **Refused as `402 spend_cap`.** Asking again for a session that is there already, with its idempotency key, is answered also when the cap is reached.
- **Usage is kept for each session, day and model.** What a crash cut short is a guess (RFC 0034), and is counted under an empty model name.
- **Sessions that ran before the cap was set** and have no budget in dollars are not set aside. What they spend counts.

**Step 3, webhooks, is built.** What was settled:

- **The message is stored with the event it is about,** in one write. So a crash cannot lose it.
- **Its body is made from the record when it is sent,** as the session was at that event. Every try sends the same bytes.
- **One application that is slow or away holds up no other.** Up to 8 messages go to each at a time, and each has 20 seconds to be answered.
- **When a fleet gives a session up,** the server says that it ended. If its worker comes back later, the application is not told a second time.
- **Setting the address makes a new secret,** also when the address is the same. Messages that wait are signed with the new one. There is no time in which both secrets work: a message refused in between is tried again.
- **The log never shows the address's path,** which may hold a secret.

**Step 4, the OpenAPI file and the SDKs, is built.** What was settled:

- **The Go types are the one place where the API's data is written down.** `make api` makes `docs/openapi.json` and the types of the TypeScript and Python SDKs from them, comments included. A test fails when one of the files is behind.
- **The calls of each SDK are written by hand.** They are short, and read better than made ones.
- **Neither new SDK needs another package.** TypeScript uses `fetch` and Web Crypto, and Python its standard library.
- **Their tests run against a real `aw serve`,** as the Rust SDK's do. `internal/testservice` starts it.
- **`readWebhook` in all four SDKs** checks a message, each tested with the example of the specification.
- **On npm and PyPI since 0.1.0** (2026-12-29). A version tag publishes them, once the maintainer approves: [Making a release](../releasing.md).
- **The Python package is `agentfellows-workspace`, imported as `agentfellows_workspace`** (2026-12-29). On PyPI, `agent-workspace` belongs to another project. A different import name keeps the two from clashing. On npm it is `@agentfellows/agent-workspace`.
- **One version number for `aw` and the SDKs,** from the tag of the release. Below 1.0 a new middle number may change things, and [`CHANGELOG.md`](../../CHANGELOG.md) says which.
- **`sdk/check-packages.sh` builds both packages,** installs them in empty folders and uses them against a real service. It runs on every pull request.
- The Rust SDK has what an application needs, and not the owner's calls about applications.

**Step 5, the sample application, is built:** [`examples/sample-app`](../../examples/sample-app), explained in [Building an application](../building-an-application.md). A test runs it against the service, from its Start button to the result that the webhook brings.

**Checked on one Mac only:** `aw serve` and a fleet in the tests, and the sample in a browser with Docker. Not yet on a cloud.

**Run once with a real model,** on 2026-12-28: the sample on one Mac, with Claude Code and DeepSeek, and a cap of $1. The agent did two small tasks in 5 model calls. The record, `GET /v1/usage`, `aw app list` and the webhook had the same cost, and a second session with a $1 budget was refused with `spend_cap`. The model key was not found in the sandbox, the record or the logs. The cost itself was too high, because DeepSeek repeats the name of the model it was asked for. RFC 0010's `models` corrects that, and has been tested with a stand-in provider only.
