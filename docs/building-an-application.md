# Building an application

Status: living document · Last updated: 2026-12-28
Related: [How the service API works](service-api.md), [Sharing a session](sharing-a-session.md), [RFC 0036](rfcs/0036-several-applications.md) (the design)

Your application can give each of its users an AI coding agent, in a sandbox, under your limits. Agent Workspace runs the agents. Your application decides who gets one, and what happens with the result.

This page builds one from start to end. The code is in [`examples/sample-app`](../examples/sample-app): one Python file, one web page and one session file. It uses only the public API.

## What it does

A visitor clicks **Start** and gets a terminal with an agent in your page, for 15 minutes and at most $1. When it is over, the page shows what it cost.

```text
 the visitor's browser        your application               Agent Workspace
 ─────────────────────        ────────────────               ───────────────
 clicks Start ──────────────► create_session ──────────────► prepares a sandbox
                              create_join_token ───────────► makes a link
 shows <aw-terminal> ◄─────── the link
 types ◄────────────────────────────────────────────────────► the agent
                              /webhook ◄──── session.ended ─ time is up, or it exits
 shows the result ◄────────── the result
```

Three things to see here:

- **The visitor's terminal talks to Agent Workspace,** not through your server.
- **Your key stays on your server.** The browser gets only a link, which opens one session.
- **You are told when it ends.** Your server does not have to wait or keep asking.

## Run it

You need Docker, Go, and Python 3.11 or later. Do this in a copy of this repository.

**1. Start the service.** `--embed-origin` names the site whose pages may show a terminal.

```sh
make build image
export AW_UPSTREAM_API_KEY=...        # your model key
bin/aw serve --embed-origin http://127.0.0.1:8000
```

**2. In a second terminal, add your application.** This prints a key and a secret, once.

```sh
bin/aw app add sample --cap 20 --webhook http://127.0.0.1:8000/webhook
```

**3. Start the application** with both. The first two lines install the SDK in a folder of its own.

```sh
python3 -m venv .venv
.venv/bin/pip install agentfellows-workspace
export AW_APP_KEY=aw-app-...  AW_WEBHOOK_SECRET=whsec_...
.venv/bin/python examples/sample-app/app.py
```

**4. Open** <http://127.0.0.1:8000> and click Start.

The sample's agent is Claude Code, which asks for Claude models. With another provider's key, such as DeepSeek's, [name the provider's models](pricing.md#a-provider-that-repeats-the-name-it-was-asked-for) first. Otherwise the costs you see may be wrong.

To see it end early, type `/exit` in the agent. The result appears below the title.

## How it works

### Start a session

```python
session = client.create_session({
    "manifest": Path("session.yaml").read_text(),
    "labels": {"visitor": visitor},
})
link = client.create_join_token(session["id"])["url"]
```

- **The [session file](../examples/sample-app/session.yaml) holds the rules:** which agent, how long, how much money, which network. They are enforced outside the agent, so nothing the visitor types can change them.
- **A label is your own note on a session.** It comes back with every answer and every webhook, so you know whose session it is. Use an ID, and never a name or an email.
- **The clock starts when the visitor's terminal opens,** not when you create the session.

### Show the terminal

```html
<script type="module" src="http://127.0.0.1:7171/share/aw-terminal.js"></script>
<aw-terminal url="THE LINK"></aw-terminal>
```

A link works once. The browser that opened it can reload the page and come back.

### Hear that it ended

```python
try:
    message = read_webhook(WEBHOOK_SECRET, self.headers, body)
except WebhookError:
    ...  # answer 401
```

- **Always check the signature.** Anyone can send a request to your address.
- **Expect a message twice.** Storing the same result again must change nothing.
- **If your server was away,** the message comes later: the service tries for about three days.

### When it is refused

| `code` | What happened | What to tell the visitor |
|---|---|---|
| `spend_cap` | This session's budget does not fit under your monthly cap | Try later |
| `full` | Every place is taken | Try later |
| `draining` | The service is being updated | Try again soon |

## Before real users

The sample leaves these to you:

- **Sign people in.** The sample knows a visitor only by a cookie.
- **Keep the sessions in your database.** The sample forgets them when it restarts.
- **Limit how often one person can start.** The cap protects your money, but one person could use all of it.
- **Use HTTPS** for the service and for your site: [Serving over TLS](service-api.md#serving-over-tls). Then name your site's address in `--embed-origin`.
- **Run it on a server:** [one cloud server](cloud-server.md), or [many machines](fleet.md). Your code stays the same.

## Where to look next

| You want to | See |
|---|---|
| Run agents with nobody at a terminal | [Headless sessions](headless-sessions.md) |
| Let the agent call your application's own tools | [aw-tool](aw-tool.md) |
| See what each customer used | [What was used](service-api.md#what-was-used), with `group_by=label:NAME` |
| Know exactly what an agent did | The session's record: `client.events(id)` |
| Use Go, Rust or TypeScript | [The SDKs](service-api.md#2-one-session-from-the-applications-side) |
| Use another language | [`openapi.json`](openapi.json) |
