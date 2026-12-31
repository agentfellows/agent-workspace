# How the service API works

Status: living document · Last updated: 2026-12-28
Related: [RFC 0004](rfcs/0004-platform-api-and-sdks.md) (slice 1 is what is built), [How a headless session works](headless-sessions.md), [ADR 0012](decisions/0012-sqlite-store.md) (the store), [ADR 0008](decisions/0008-standalone-open-source-platform.md)

A picture-first explanation of `aw serve`: how an application, instead of a person at a
terminal, hands an agent a job, watches it, and gets back a result and a record. Everything
shown is built and tested. The outputs below are from a run on 2026-10-04 with a stand-in
harness.

## 1. The picture

```text
   YOUR APPLICATION                          THE MACHINE RUNNING aw serve
   ────────────────                          ────────────────────────────

   an SDK           or  any HTTP client      ┌──────────── aw serve  127.0.0.1:7171 ─────────────┐
                                             │                                                   │
   Authorization: Bearer <API key>  ───────► │  checks the key                                   │
                                             │                                                   │
   POST /v1/sessions                         │  validates the manifest, starts the session  ───► one headless session
     {manifest, prompt}           ◄───────── │  201 {id, status: created}  (returns at once)     │   sandbox, edge, gateway
                                             │                                                   │   exactly as with aw run
   GET  /v1/sessions/{id}/events?follow=1    │  streams the record as it is written              │        │
                                  ◄───────── │  id: 1  event: session.created  data: {...}       │        │ writes events
                                             │  ...                                              │        ▼
                                             │  ends after the session's last event              │   aw.db (the ledger)
   GET  /v1/sessions/{id}         ◄───────── │  state folded from the record                     │        ▲
   GET  /v1/sessions/{id}/output  ◄───────── │  what the agent printed (agent output)            │        │ also written by
   POST /v1/sessions/{id}/revoke  ───────►   │  stops it: outcome revoked                        │   aw run on the CLI
                                             └───────────────────────────────────────────────────┘
```

Three things to take from it:

- **Creating a session returns at once.** The answer has the session's ID before anything
  has run. The application then follows it, polls it, or waits for it.
- **The record is the API.** State, events and totals come from the same store `aw run`
  writes. A session started on the command line shows up here too.
- **The owner's model key stays where it was.** The service holds it the way `aw run` does,
  and gives it to each session's gateway. Callers never see it.

## 2. One session, from the application's side

### With the Go SDK

```go
c := aw.New("http://127.0.0.1:7171", apiKey)

s, err := c.CreateSession(ctx, aw.CreateSessionRequest{
    Manifest: manifestYAML,
    Prompt:   "Summarise the open issues",
})

for ev, err := range c.Follow(ctx, s.ID, 0) {    // every event as it is written
    if err != nil { return err }
    log.Println(ev.Seq, ev.Type)
}

rc, err := c.FollowOutput(ctx, s.ID)               // or: the agent's output, live
final, err := c.Wait(ctx, s.ID)                    // outcome, exit code, totals
out, err := c.Output(ctx, s.ID)                    // what the agent printed
```

### With the Rust SDK

The crate in `sdk/rust` mirrors the Go SDK.

```rust
let c = agent_workspace::Client::new("http://127.0.0.1:7171", &api_key);

let s = c.create_session(&CreateSessionRequest {
    manifest: manifest_yaml,
    prompt: "Summarise the open issues".into(),
    ..Default::default()
}).await?;

let mut events = c.follow(&s.id, 0).await?;        // every event as it is written
while let Some(event) = events.next().await {
    let event = event?;
    println!("{} {}", event.seq, event.kind);
}

let final_state = c.wait(&s.id).await?;            // outcome, exit code, totals
let out = c.output(&s.id).await?;                  // what the agent printed
```

Its tests (`cargo test` in `sdk/rust`) build `aw` and run them against a real `aw serve --sandbox none`.

### With the TypeScript SDK

It is for servers: Node.js 22 or later, Deno and Bun. It needs no other package. Keep the key out of the browser.

```sh
npm install @agentfellows/agent-workspace
```

```ts
import { Client } from "@agentfellows/agent-workspace";

const client = new Client("http://127.0.0.1:7171", apiKey);
const { id } = await client.createSession({ manifest, prompt: "Summarise the open issues" });

for await (const event of client.follow(id)) {     // every event as it is written
  console.log(event.seq, event.type);
}

const session = await client.wait(id);             // outcome, exit code, totals
const out = await client.output(id);               // what the agent printed
```

Answers have the API's own names, such as `session.created_at`. An error is an `APIError` with a `code`. To stop waiting, pass a `signal`: `client.wait(id, { signal: AbortSignal.timeout(60_000) })`.

### With the Python SDK

It runs on Python 3.11 or later, and needs no other package.

```sh
pip install agentfellows-workspace
```

```python
from agentfellows_workspace import Client

client = Client("http://127.0.0.1:7171", api_key)
session = client.create_session({"manifest": manifest, "prompt": "Summarise the open issues"})

for event in client.follow(session["id"]):         # every event as it is written
    print(event["seq"], event["type"])

session = client.wait(session["id"])               # outcome, exit code, totals
out = client.output(session["id"])                 # what the agent printed
```

Answers are dicts, with types for your editor. An error is an `APIError` with a `code`. With asyncio, use `await asyncio.to_thread(client.wait, id)`.

### In other languages

[`docs/openapi.json`](openapi.json) describes the whole API as OpenAPI 3.1. Most languages have a tool that makes a client from it. Tests compare it with what `aw serve` and the fleet's server answer, so it does not fall behind.

`aw` and the SDKs share one version number. Use the same one for both: they were tested together. [`CHANGELOG.md`](../CHANGELOG.md) says what changed.

### Serving over TLS

With a certificate and its key, both PEM, `aw serve` listens on any address over HTTPS ([RFC 0025](rfcs/0025-serving-over-tls.md)):

```sh
aw serve --addr 0.0.0.0:7171 --tls-cert cert.pem --tls-key key.pem
```

- TLS 1.2 or later. `/v1/health` is served over HTTPS too, and still needs no key.
- A renewed certificate takes effect at the next connection, with no restart: `aw serve` reads the files again when they change. A renewal written halfway keeps the certificate before until both files load.
- Without both flags, `aw serve` listens on loopback only, over plain HTTP.

A certificate from a public authority is trusted by every client. One made inside a cluster, such as with Helm's `genCA` and `genSignedCert` or with cert-manager, is signed by an authority of the cluster's own, which the client must trust:

```go
opt, err := aw.WithRootCertificate(authorityPEM)
c := aw.New("https://sandboxes.default.svc:7171", key, opt)
```

```rust
let c = Client::with_root_certificate("https://sandboxes.default.svc:7171", &key, &authority_pem)?;
```

Trust the authority that signs the certificate: the Rust client refuses an authority's own certificate used as a server's.

### The same with curl

```sh
KEY=$(cat ~/.agent-workspace/api-key)

curl -s -H "Authorization: Bearer $KEY" \
     -d '{"manifest":"version: 1\nname: smoke\nduration: 1m\nagent: {harnesses: [opencode], model: claude-sonnet-5}\nbudget: {cost_usd: 1}\n","prompt":"hello from curl"}' \
     http://127.0.0.1:7171/v1/sessions
```

The stream, as it arrived:

```text
id: 1
event: session.created
data: {"seq":1,"time":"2026-10-04T22:30:32.363493Z","session_id":"PECVS","source":"control-plane",
       "type":"session.created","data":{"name":"smoke2","duration":"1m0s",...,"mode":"headless"}}

event: policy.unenforced · policy.unenforced · sandbox.ready · session.started · harness.started
       harness.exited · sandbox.removed · session.ended            ← then the stream closes
```

The state afterwards:

```json
{"id":"EM4BP","name":"smoke","mode":"headless","status":"ended","outcome":"completed",
 "harness_exit_code":0,"created_at":"2026-10-04T22:30:22.382992Z",
 "ended_at":"2026-10-04T22:30:22.618417Z","totals":{"requests":0,"tokens":0,"cost_usd":0},
 "unenforced":["filesystem","network.egress"]}
```

That run used `--sandbox none` and a stand-in harness that makes no model calls, which is
why the totals are zero and two policies are listed as unenforced.

### Retrying safely

A caller that retries, after a timeout, a crash or a restore, sends an idempotency key so
that a retry never starts a second agent ([RFC 0015](rfcs/0015-idempotent-session-creation.md)):

```go
s, err := c.CreateSession(ctx, aw.CreateSessionRequest{
    Manifest: manifest, Prompt: prompt,
    IdempotencyKey: "job-4711", // the caller's own name for this piece of work
})
// s.Replayed: true when this returned the session an earlier request created
```

| The key | The answer |
|---|---|
| New | A new session, `201` |
| Seen before, same request | That session, in whatever state it is, `200` with `Idempotent-Replayed: true` |
| Seen before, different request | `422 idempotency_key_reused`; nothing starts |
| Reserved under 30 seconds ago, its session not started yet | `409 conflict`: retry shortly |

### Your own labels

`labels` ties a session to your own name for the work, such as a run ID ([RFC 0007](rfcs/0007-telemetry.md)):

```json
{"manifest": "…", "prompt": "…", "labels": {"run_id": "run-81"}}
```

- They come back with the session, are in its record, and are on every span of its telemetry, as `aw.label.run_id`. The agent never sees them.
- At most 16. A key is up to 40 lowercase letters, digits, `_`, `.` or `-`. A value is 1 to 200 characters on one line.
- **No names or emails of people.** Labels go wherever your telemetry goes. Use an ID that means something only to you.
- A retry with the same idempotency key must have the same labels.

`aw run --label run_id=run-81` does the same.

## 3. Revoking

```text
 application                    aw serve                         the session
 ───────────                    ────────                         ───────────
 POST /revoke  ───────────────► is it running here?  yes
 ◄──────────── 202 revoking     cancel it, cause: revoked ─────► harness and everything it
                                                                 started are stopped
                                                                 session.revoked  {"by":"owner"}
                                                                 session.ended    outcome: revoked
 Wait() returns  ◄───────────── state: ended, revoked
```

| Revoke a session that is… | Answer |
|---|---|
| Running in this service | `202`, and it ends as `revoked` within seconds |
| Already ended | `409 conflict` |
| Running in another process, such as `aw run` | `409 conflict`: only its own process can stop it |
| Unknown | `404 not_found` |

Stopping the service itself with Ctrl-C interrupts every session it is running. They end as
`interrupted`, with their sandboxes removed. Stopping it with `SIGTERM`, as `systemctl stop`
does, leaves shared sessions running for the next `aw serve` to go on with, and interrupts the
others ([RFC 0034](rfcs/0034-shared-sessions-survive-a-restart.md)). `aw serve --end-sessions`
ends those that were left.

## 4. Warm sessions

A headless session whose manifest has `warm` keeps its sandbox between turns ([RFC 0032](rfcs/0032-warm-sessions.md)). An application that answers each message of a conversation with a session gives the next message to the same sandbox, and the harness finds the files the last one left.

```yaml
warm:
  quiet: 5m    # how long it waits for a turn: 1 to 30 minutes
  life: 1h     # how long after its first turn it takes one; 1h if left out, at most 24h
```

```text
 application                         aw serve                          the session
 ───────────                         ────────                          ───────────
 POST /v1/sessions  ───────────────► runs turn 1 ────────────────────► harness exits 0
                                                                       every process stopped,
                                                                       session.idle, status idle
 POST /v1/sessions/{id}/turns ─────► the manifest fits? ─────────────► turn.started, the turn's
   {manifest, prompt}                                                  inputs and skills, the
 ◄──────────── 201, turns: 2                                           harness started again
                                                                       turn.ended, session.idle
 POST /v1/sessions/{id}/end ───────► idle? cancel it ────────────────► sandbox removed
                                                                       session.ended  outcome:
                                                                       idle_ended, reason: end
```

- **A turn's manifest** may differ from the session's only in `name`, `duration`, `budget`, `inputs`, `skills` and each tool service's `token`. Anything else shaped the sandbox, and is refused with `422 turn_mismatch` naming the field. The session's output format and upstream apply to every turn.
- **Between turns** nothing runs in the sandbox, and the gateway refuses the session's token. Its files, workspace and what the agent installed stay.
- **A turn that does not complete** (it fails, runs out of time or budget, or is revoked) ends the session.
- **A warm session ends while idle** when its quiet time or life runs out, when its owner ends it, when another session asks for its named workspace, or when the service stops. Its outcome is then `idle_ended`, and `reason` says which: `quiet`, `life`, `end`, `workspace` or `stopped`.
- **Each turn apart:** a session's `turns` counts them; `?turn=N` on `/events` and `/output` gives one turn's, and with `follow=1` the stream ends when the session is idle after that turn. A turn's events lie between its `turn.started` and its `turn.ended`, which has its outcome and totals; the session's totals are every turn's together.
- **Repeating a turn's request** with the same `Idempotency-Key` returns the session with the turn it started.

| Request | Answer |
|---|---|
| A turn for an idle warm session | `201`, the session running the turn |
| A turn for a running, ended or cold session | `409 conflict` |
| A turn whose manifest changes the sandbox | `422 turn_mismatch` |
| `end` for an idle session | `202`, and it ends as `idle_ended` |
| `end` for a running session | `409 conflict`: revoke it instead |

## 5. Shared sessions

A session whose manifest has `sharing: {join: true}` takes no prompt: a person joins it from a browser and types ([Sharing a session](sharing-a-session.md)). It is `waiting`, with no clock running, until they do.

| Request | Answer |
|---|---|
| `POST /v1/sessions` with `{manifest, join_by?}` | `201`. `join_by` is when it ends if nobody has joined: 24 hours if left out, at most 7 days |
| `POST /v1/sessions/{id}/join-tokens` | `201 {token, url, expires_at}`: a link for one person to type, for one use within 15 minutes. With `--ssh-addr`, `ssh` has the same invitation for a terminal: `{command, code, host_key}` |
| `POST /v1/sessions/{id}/observer-tokens` | The same, to watch only, for an hour |
| `GET /v1/sessions/{id}/recording` | The terminal as an asciicast v2 file, or `404` if there is none |
| A token for a session that is not shared, or has ended | `409 conflict` |

The SDKs have `CreateJoinToken`, `CreateObserverToken` and `Recording` in Go, and the same in the others: `createJoinToken` in TypeScript, `create_join_token` in Rust and Python.

## 6. What is refused before anything runs

| Request | Answer |
|---|---|
| No `Authorization: Bearer` key, or the wrong one | `401 unauthorized` |
| An application's key, for what only the owner may do | `403 forbidden` |
| No prompt, and the manifest does not have `sharing.join` | `400` |
| A shared session with a prompt, with `warm`, or with `--sandbox none` | `400` |
| A manifest with problems | `400`, every problem listed |
| An output format other than text, json or stream-json | `400` |
| A harness the manifest does not allow | `400` |
| A named workspace another session is using | `409 conflict` |
| Every slot is taken (`aw serve --slots 8`) | `503 full`, with `Retry-After` |
| The application has as many sessions as it may (`aw app add --sessions`) | `503 full`, with `Retry-After` |
| The budget does not fit under the application's spending cap | `402 spend_cap` |
| The service is draining | `503 draining` |
| On a fleet's server: the session's machine is not connected | `503 unavailable`, with `Retry-After` |
| Listening beyond this machine (`--addr 0.0.0.0:7171`) without `--tls-cert` and `--tls-key` | `aw serve` will not start: the key would cross the network in clear |

A refused request leaves no session behind. When it was refused as `full` or `draining`, its idempotency key can be used again.

### How much room there is

`aw serve --slots 8` has at most 8 sessions at once ([RFC 0035](rfcs/0035-a-fleet-of-workers.md)). An application with several machines can ask each one, and pick:

```text
GET /v1/capacity                       {"slots": 8, "used": 5, "free": 3, "draining": false}
PUT /v1/capacity  {"draining": true}   no new sessions; those there are go on
```

- A session has its slot until it is over, also while it is idle or waits for someone to join, because its sandbox is there all the time.
- Without `--slots` there is no limit, `slots` is 0 and `free` says nothing.
- **Before you turn a machine off,** set `draining` and wait until `used` is 0. It is forgotten when the service restarts.
- **A fleet's server** answers for all its machines, and adds `waiting`: the sessions it has accepted and has no room for yet, whose status is `queued`. Start more machines when it stays above 0. A machine that is offline adds no `slots`, but its sessions count in `used` until they are given up, so go by `free` and `waiting`. A session can ask for a kind of machine with `needs`, such as `{"region": "eu"}`.
- The SDKs have `Capacity` and `SetDraining` in Go, and the same in the others.

## 7. What to trust

| You get | Written by | Trust it? |
|---|---|---|
| Events, and the state folded from them | `aw` and the gateway | Yes. The agent cannot write to them |
| Totals and outcome | Folded from those events | Yes |
| `GET /output`, and `?follow=1` live; `GET /recording` | The agent | No. It is the agent's own account. It is served as plain text with `X-Agent-Workspace-Trust: agent-output` |

## 8. Where the key is

```text
AW_API_KEY set?   yes ──► that is the owner's key
                  no  ──► $AW_HOME/api-key, created on first start (owner-only), e.g. aw-key-3f9c…
```

Anyone who can read that file can do everything on this service, and run sessions on the owner's model credential.

### A key for each application

When several applications share a service, give each a key of its own ([RFC 0036](rfcs/0036-several-applications.md)). Do not give them the owner's.

```sh
aw app add training-site --cap 200 --sessions 10     # prints its key, once
aw app list                                          # with what each spent this month
aw app remove training-site                          # its keys stop working, and its sessions end
```

| | An application | The owner |
|---|---|---|
| Sessions, their events, output and links | Its own. Another's answer `404`, as if they were not there | All, each with its `app` |
| Named workspaces, idempotency keys | Its own. Two applications may use the same name | |
| Upstream profiles | Those given with `--upstream`, or the default one | All |
| `GET /v1/capacity` | Its own sessions, and how many more it may start | The whole service |
| Applications, workers, draining | `403 forbidden` | Yes |

- **`--sessions` is how many it may have at once,** those that wait for a machine included. One more is refused as `503 full`.
- **`--cap` is the most its sessions may cost in a calendar month,** in US dollars. See [the spending cap](#the-spending-cap).
- **To replace a key,** `aw app new-key training-site` gives a second. Both work, so there is no break. Then drop the first: `aw app drop-key training-site 1`.
- **Only a hash of a key is stored.** If it is lost, make a new one.
- **A name cannot be used again,** also after the application was removed: its sessions stay in the record under that name.
- The commands call the `aw serve` on this machine. For a fleet, set `AW_FLEET` to its server's address.
- They use `/v1/apps`, which the Go, TypeScript and Python SDKs have too: `CreateApp`, `Apps`, `ChangeApp`, `RemoveApp`, `NewAppKey` and `DropAppKey` in Go.

### The spending cap

A session's budget is set aside when it starts. It starts only when this holds:

```text
spent this month + what its running and waiting sessions may still spend + this budget ≤ the cap
```

Otherwise it is refused as `402 spend_cap`, and the answer says the numbers. When a session ends, what it did not use is free again.

- **Each session needs `budget.cost_usd`,** and so does each turn of a warm session.
- **Refused too early?** Then the budgets are far above what sessions use. Lower them, or raise the cap: `aw app set training-site --cap 300`.
- **The month is in UTC.** Costs come from `aw`'s [price table](pricing.md), and can differ from the provider's bill. A model with no known price is charged the highest one in the table, so add its price first.

### What was used

```text
GET /v1/usage                                                 this month
GET /v1/usage?from=2026-12-01&to=2027-01-01&group_by=day      to is not included
GET /v1/usage?group_by=label:customer                         one row for each value of a label
```

```json
{"from": "2026-12-01", "to": "2027-01-01",
 "groups": [{"group": "2026-12-28", "sessions": 5, "requests": 6, "tokens": 9000, "cost_usd": 0.021}],
 "total": {"group": "", "sessions": 5, "requests": 6, "tokens": 9000, "cost_usd": 0.021}}
```

`group_by` is `day`, `model`, `app` or `label:NAME`. An application gets its own, and the owner everyone's. It agrees with the sessions' records. The SDKs have it as `Usage` or `usage`.

### Webhooks

Instead of asking again and again how a session is doing, an application can be told. Give it an address:

```sh
aw app set training-site --webhook https://training.example.com/aw    # prints a secret, once
aw app set training-site --webhook ""                                 # no more messages
```

| Message | Sent when |
|---|---|
| `session.started` | It has a sandbox, and its clock runs |
| `session.idle` | A turn of a warm session is over |
| `session.ended` | It is over, with its outcome |

```json
{"type": "session.ended", "timestamp": "2026-12-28T19:44:50Z",
 "data": {"id": "…", "app": "training-site", "status": "ended", "outcome": "completed", "labels": {"customer": "c-81"}}}
```

`data` is the session as `GET /v1/sessions/{id}` gave it at that moment. It never holds the prompt, or what the agent wrote.

**Check each message before you trust it.** Anyone can send a request to your address, but only the service can sign with the secret. Each SDK has a function for it. Give it the body as it arrived, before anything parses it:

```ts
const msg = await readWebhook(secret, request.headers, body);      // TypeScript: throws a WebhookError
```

```python
msg = read_webhook(secret, request.headers, body)                  # Python: raises a WebhookError
```

```rust
let msg = read_webhook(&secret, &headers, &body)?;                 // Rust: Error::Webhook
```

```go
body, err := io.ReadAll(r.Body)
// ...
msg, err := aw.ReadWebhook(secret, r.Header, body)
if err != nil {
	http.Error(w, "not from the service", http.StatusUnauthorized)
	return
}
```

In other languages, use a [Standard Webhooks](https://www.standardwebhooks.com/) library: the headers and the signature are the same.

- **Answer with a 2xx status within 20 seconds.** Do slow work afterwards.
- **Anything else is tried again** after 5 seconds, 5 minutes, 30 minutes, and then hours apart, for about three days. Then it is dropped, with a line in the service's log. The session is still there to read.
- **A message can arrive twice.** Its ID (`msg.id`, the header `webhook-id`) is then the same, so keep the IDs you have dealt with.
- **Messages can arrive out of order.** `session.ended` is final, whatever comes after it.
- **Setting the address again makes a new secret,** and the old one stops working at once. Messages you refuse in between are sent again.
- **The address must be `https`,** unless it is on the service's own machine. A redirect is not followed.
- Only sessions of an application have webhooks. Those started with the owner's key do not.

## 9. What the service does not do yet

- **No templates.** Each request carries its manifest.
- **Revoking needs the same process.** A session started by `aw run` can be read here but
  not stopped.
- **Only shared sessions go on after a restart.** Others end with the service. If it was
  killed, they are ended at its next start, as `interrupted`.

## 10. See it yourself

```sh
make build image
export AW_UPSTREAM_API_KEY=...                 # the owner's model key
./bin/aw serve                                 # prints where its API key is

KEY=$(cat ~/.agent-workspace/api-key)
curl -s http://127.0.0.1:7171/v1/health
curl -s -H "Authorization: Bearer $KEY" http://127.0.0.1:7171/v1/sessions
```
