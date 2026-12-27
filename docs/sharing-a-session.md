# Sharing a session

Status: living document · Last updated: 2026-12-25
Related: [RFC 0005](rfcs/0005-relay-and-joining.md) (the design), [How the service API works](service-api.md)

You set up a session, send someone a link, and they use the agent from their browser, under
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

## Afterwards

`GET /v1/sessions/{id}/recording` is the terminal as an
[asciicast](https://docs.asciinema.org/manual/asciicast/v2/) file, which `asciinema play`
plays back. It holds what was shown, not the keys pressed. The agent wrote it, so it is not
evidence; the events are. They say when the participant joined, left and came back, and when
someone watched, by connection number and never by name.

## What it does not do

- **It does not survive `aw serve` stopping.** The agent runs on inside its sandbox, but the
  service that holds its budget and its links has gone. Sessions end as `interrupted` when the
  service is stopped. [RFC 0034](rfcs/0034-shared-sessions-survive-a-restart.md) is the design
  that changes this.
- **No SSH.** Joining is from a browser.
- **No sandbox, no sharing.** `--sandbox none` is refused, since the participant would be on
  your own machine.
