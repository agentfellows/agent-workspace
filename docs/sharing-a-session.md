# Sharing a session

Status: living document · Last updated: 2026-12-31
Related: [RFC 0005](rfcs/0005-relay-and-joining.md) (the design), [How the service API works](service-api.md)

You set up a session, send someone a link, and they use the agent from their browser, or [from their own terminal](#from-a-terminal-over-ssh), under
your budget, time limit and rules. You can watch their terminal live. They install nothing,
and never see your model key.

Sharing is off unless the session file turns it on.

## Try it

```sh
make build image      # the images must have aw-shim: build them again if yours are older
export AW_UPSTREAM_API_KEY=...
bin/aw serve
```

In another terminal:

```sh
KEY=$(cat ~/.agent-workspace/api-key)
API=http://127.0.0.1:7171/v1
call() { curl -s -X POST -H "Authorization: Bearer $KEY" "$@"; }

ID=$(jq -n --rawfile manifest examples/manifests/shared.yaml '{$manifest}' | call -d @- $API/sessions | jq -r .id)

call $API/sessions/$ID/join-tokens | jq -r .url       # for the person who types
call $API/sessions/$ID/observer-tokens | jq -r .url   # for whoever watches
```

Open the first link in a browser and the agent starts. Open the second in another window to
watch.

## What happens

```text
 you                          aw serve                           the participant's browser
 ───                          ────────                           ─────────────────────────
 POST /v1/sessions ─────────► sandbox prepared
                              status: waiting, no clock yet
 POST …/join-tokens ────────► a link, for one use ─── you send ─► opens it
                              clock starts, agent starts  ◄─────  joined
                                                          ◄─────► types, sees the terminal
                                                                  laptop closed: agent runs on
                                                          ◄─────  opened again: same session
                              time up, budget spent, agent
 events, recording ◄───────── exits, or you revoke it     ─────►  told how it ended
```

- **The clock starts when the participant joins.** If nobody has joined after 24 hours, the
  session ends as `not_joined`. Give `join_by` when creating it to choose the time, up to 7
  days ahead.
- **A join link works once, within 15 minutes.** The browser that opened it can reload,
  close and come back until the session ends. To move to another computer, make a new link:
  the newest one to be opened gets the keyboard, and the window before it is told so.
- **A watching link works for an hour, for anyone who has it.** Watchers cannot type: the
  service ignores what their browser sends.
- **The session ends when the agent exits,** when its time or budget runs out, or when you
  revoke it.

## The settings

```yaml
sharing:
  join: true             # default false
  paste: true            # default true
  show_observers: true   # default true
```

- `paste: false` makes the page refuse pasted text. It discourages, and does not prevent:
  someone technical can get around a web page. So the session's record lists `sharing.paste`
  as `policy.unenforced`.
- `show_observers: false` hides from the participant that someone is watching. If you set
  it, tell them in some other way.
- `observers: {live: false}` refuses watching links, and `observers: {record: false}` makes
  no recording of the terminal. The session's events are always recorded, and its owner can
  always follow those, so both are still listed as unenforced.

## In your own page

Your server asks for the link and gives it to your page. Keep the API key on your server.

```html
<script type="module" src="https://aw.example.com/share/aw-terminal.js"></script>
<aw-terminal url="THE LINK" style="height: 600px"></aw-terminal>
```

Name your site when starting the service, or browsers on it are refused:

```sh
aw serve --embed-origin https://app.example.com
```

The element tells the page what happens: `connected`, `reconnecting`, `ended` (with
`detail.outcome`) and `error` (with `detail.code` and `detail.message`). Set its font with
the CSS variables `--aw-font-family` and `--aw-font-size`.

On your own page the browser keeps what it needs to reconnect in `localStorage`, where your
page's scripts can read it. On the service's own page it is in a cookie that scripts cannot
read.

## From a terminal, over SSH

Some people would rather use their own terminal than a browser. Start the service with an
address for SSH:

```sh
aw serve --ssh-addr :2222
```

Each invitation to join then also has a command and a code:

```sh
call $API/sessions/$ID/join-tokens | jq .ssh
```

```json
{
  "command": "ssh -p 2222 7K9PQJX4WM2B8C1D@aw.example.com",
  "code": "7K9P-QJX4-WM",
  "host_key": "SHA256:waoBKN0nDp4QitljIttHz7q53EemCiPFFjHJx8sQjPI"
}
```

Send the person all three. They run the command, compare the fingerprint their terminal shows the
first time with `host_key`, and type the code. They need no account and no key on your server.

- **The link and the code are one invitation.** Once either is used, neither works.
- **To come back,** they run the same command. Their SSH key is remembered for this session, so
  there is no second code. Without an SSH key they need a new invitation.
- **Five wrong codes** and the code stops working. The link still does.
- **The time and budget left** are in the title of their window.
- **To leave without ending the session,** they close the window. The agent works on.
- **There is only the agent's terminal:** no commands, no files, no forwarding.
- **`paste: false` does nothing here,** since a terminal does not say what was pasted.
- **Watching** is for a browser only.

When people reach SSH at another name or port, such as behind a load balancer, say so with
`--ssh-public join.example.com:22`. The service's own key is made at the first start and kept in
`$AW_HOME/ssh_host_ed25519_key`. Keep that file when you move the service, or everyone's terminal
warns that the server has changed.

## Who can reach the link

The participant's browser must be able to reach `aw serve`.

| Where `aw serve` runs | Who can join |
|---|---|
| A server with a public address and a certificate | Anyone with the link |
| Your machine, with a certificate | People on the same network |
| Your machine, without one | You, in a browser on that machine |

[Serving over TLS](service-api.md#serving-over-tls) says how to add a certificate. Behind a
proxy that has the public address, add `--public-url https://aw.example.com`, so the links
use it. The proxy must pass WebSockets on.

## On a fleet

On a fleet ([RFC 0035](rfcs/0035-a-fleet-of-workers.md)), links lead to the fleet's server, so
give `--public-url`, `--embed-origin` and `--ssh-addr` to `aw fleet start`. The machine that runs the session
needs no public address. While a session waits for a machine it has no link: ask again when the
answer is `503`.

## Afterwards

`GET /v1/sessions/{id}/recording` is the terminal as an
[asciicast](https://docs.asciinema.org/manual/asciicast/v2/) file, which `asciinema play`
plays back. It holds what was shown, not the keys pressed. The agent wrote it, so it is not
evidence; the events are. They say when the participant joined, left and came back, and when
someone watched, by connection number and never by name.

## When `aw serve` restarts

A shared session goes on, whether `aw serve` was stopped for an update or crashed. This works
with Docker and Apple's containers ([RFC 0034](rfcs/0034-shared-sessions-survive-a-restart.md)).

**What the participant sees:** "Reconnecting", then the same screen as before. They need no
new link. What they type while `aw` is away is lost.

**What the agent sees:** its model stops answering. An answer that was half-way is cut. It is
asked for again, or not, as the agent does:

| Agent | Its model call was cut, and `aw` was back within 4 seconds |
|---|---|
| Claude Code, OpenCode, pi | Asked again by itself, and went on |
| Codex | Not known. It opens at a terminal, and this was not tried |
| kodelet, goose | Not known. Their images start them for one question, not for a person at a terminal |

An agent gives up after some tries. After a longer stop, the participant may have to type
"go on".

**What the owner should know:**

- **The time runs on.** If it runs out while `aw` is away, the session ends as `expired` at
  the next start.
- **A crash can make the budget look more used than it was.** For a call that a crash cut, `aw`
  cannot know what it cost, so it counts the most it could have. A planned stop counts it as usual.
- **After about a minute without `aw`, the sandbox has no internet,** not even the allowed sites.
- **Ctrl-C ends every session,** as before. `systemctl stop` and `kill` let go of them. To end what was let go: `aw serve --end-sessions`, with the same `--sandbox`.
- **Build the images again** (`make image`, or `make image-apple`) if they are from before this.
  With older ones a session ends on a restart, and its log says so.
- **While a session runs, its folder has a file with its secrets,** `resume.json`, which only
  the owner can read. It is removed at the end. Give each session a tool token of its own that
  does not last long.

A session that cannot go on, because its sandbox is gone for example, ends as `interrupted`
with the reason in `error`.

## What it does not do

- **It does not survive a restart of Docker or of the machine,** which stops the sandboxes.
- **No SSH.** Joining is from a browser.
- **No sandbox, no sharing.** `--sandbox none` is refused, since the participant would be on
  your own machine.
