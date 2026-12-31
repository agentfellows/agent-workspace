# RFC 0005: Relay and joining

- **Status:** Accepted · steps 1 to 4 built on 2026-12-25, joining over SSH on 2026-12-31; what was built differently is under [Implementation status](#implementation-status)
- **Created:** 2026-09-28
- **Component:** `internal/relay`, `internal/shim`, `internal/sshjoin`, `cmd/aw-shim`, `sdk/embed`, `internal/session`, `internal/controlplane`
- **Related:** [ADR 0003](../decisions/0003-charm-bubble-tea-for-the-tui.md), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0007](../decisions/0007-harness-owns-the-terminal-in-m0.md), [ADR 0009](../decisions/0009-participants-and-joining.md), [RFC 0002](0002-event-ledger.md), [RFC 0004](0004-platform-api-and-sdks.md)

## Summary

The relay connects people to the agent's terminal inside a sandbox. One participant
controls the terminal; any number of observers watch it read-only. Participants join from a
browser, through a link or a terminal embedded in the application's page. The terminal is
owned by a small shim inside the sandbox, so the agent keeps running through dropped
connections and relay restarts.

Sharing is optional. A session is private unless its owner turns sharing on, and nothing
changes for sessions that are not shared. The relay is part of `aw serve`, so whoever runs
Agent Workspace hosts it: no service of the project's own is involved.

## What is built first

Decided on 2026-12-25 by the maintainer. The rest of this RFC describes the whole design;
this table says which parts come first.

| Step | What it gives |
|---|---|
| 1. The shim (§2) | The agent keeps running when nobody is connected |
| 2. Joining from a browser (§5) | A single-use link; one participant types, and can reconnect |
| 3. Watching (§3) | The owner sees the same terminal live, read-only |
| 4. The embedded terminal (§5) | The same terminal inside an application's own page |
| 5. Joining over SSH (§5) | The participant uses their own terminal |
| Later, if needed | The owner taking control of the keyboard for a while |

Not planned: several people sharing or passing the keyboard, and an agent for each person
in one session.

## Motivation

In M0 the owner's own terminal is handed to the agent (`docker exec -it`), and observing
means tailing the ledger in a second terminal ([ADR 0007](../decisions/0007-harness-owns-the-terminal-in-m0.md)).
Delegation (M1) needs:

- a participant on another machine, often in a browser, with nothing to install;
- owners and reviewers watching the same terminal live;
- sessions that survive flaky networks, closed laptops and relay deploys;
- join credentials an application can hand out safely ([ADR 0009](../decisions/0009-participants-and-joining.md)).

## Design

### 1. Overview

```text
 browser (embed SDK / hosted page) ──wss──┐
                                          ├──► relay ──attach──► aw-shim (inside sandbox) ──PTY──► agent (claude, codex, …)
 terminal (ssh join.<host>) ──────ssh─────┘      │  ▲
                                                 │  └── status: timer, budget (from the ledger)
 observers (browser or ssh, read-only) ──────────┘
                                                 └──► ledger: participant.* / observer.* events
                                                 └──► terminal recording (asciicast)
```

| Piece | Runs | Job |
|---|---|---|
| **aw-shim** | Inside the sandbox, as the container's main process | Owns the PTY and the agent process; serves attach connections on a Unix socket; keeps the agent alive while nobody is attached |
| **relay** | On the sandbox host (M1); near sandboxes later | Authenticates joins, multiplexes one controller and many observers onto the shim, keeps a screen model for snapshots, adds status, records output |
| **embed SDK** | In the application's web page | xterm.js terminal plus status bar, speaking the relay's WebSocket protocol |
| **hosted join page** | Served by the relay | The embed SDK on a minimal page, for applications that send a link instead of embedding |
| **SSH front end** | In the relay, built on Charm Wish | Same session stream over SSH; renders the terminal plus a status line |

### Turning sharing on

A session file asks for it. Left out, it is off:

```yaml
sharing:
  join: true          # a participant may join from a browser. Default false
  paste: true         # the participant may paste text in. Default true
  show_observers: true   # the participant is told when someone is watching. Default true
```

- **Off:** the service gives out no join or observer tokens for the session (`409 conflict`),
  and starts no relay for it.
- **`paste: false` discourages pasting; it does not prevent it.** The page refuses the paste
  and says why. Text can still be typed in, and someone technical can get around the page.
  The relay cannot tell pasted keys from typed ones with certainty. So the setting is
  recorded as `policy.unenforced`, as every rule is that nothing outside the participant's
  control enforces ([ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md)).
- **`show_observers: false`** hides that someone is watching. An application that sets it is
  responsible for telling its participants in another way.

### 2. The shim owns the terminal

The agent must not die when a connection drops or the relay restarts. So the PTY isn't
held by the relay (as `docker exec -it` does in M0). It's held by `aw-shim`, a small static
Go binary copied into every sandbox and started as its entrypoint:

```text
container start ─► aw-shim --socket /run/aw/pty.sock -- claude
                     ├─ allocates a PTY, starts the agent on it
                     ├─ buffers output while nothing is attached
                     └─ accepts one attach at a time from the relay:
                          frames: data (both ways), resize, signal, exit
relay ─► docker exec <sandbox> aw-shim attach   (stdio carries the frames)
```

- If the relay restarts, it re-attaches; the agent never noticed.
- Only the relay can attach; the socket isn't reachable from the network.
- When the agent exits, the shim reports the exit code and the relay records
  `harness.exited`. The shim then exits and the sandbox stops.
- The same shim works over a Firecracker vsock later, so the relay protocol doesn't change
  when the sandbox provider does.

M0's local path (`aw run` handing the owner's terminal straight to `docker exec -it`)
stays available for local use.

### 3. Roles and connections

| Role | Input | How many | Credential |
|---|---|---|---|
| **Participant** | Read-write | One active controller | Join token, SSH code, or resume lease |
| **Observer** | Read-only | Many | Observer token |

- **One controller.** If the participant connects again (a second tab, or a new laptop),
  the new connection takes control and the old one is told `moved` and closed. This avoids
  two keyboards typing into one agent.
- **Observers can never send input.** The relay drops observer input server-side; the
  client-side read-only flag is only a convenience.
- **The participant sees when someone is watching,** unless `sharing.show_observers` is
  false. The page shows that there are observers, not who they are: the platform does not
  know names (ADR 0009).
- **Terminal size follows the controller.** Observers receive the controller's size and
  scale or letterbox to fit. SSH observers with smaller windows see a clipped view.

### 4. Credentials

| Credential | Issued by | Lifetime | Use |
|---|---|---|---|
| **Join token** | API (`POST /v1/sessions`, `POST /v1/sessions/{id}/join-tokens`) | 15 min default, single use | Embedded terminal and hosted link |
| **SSH code** | Same calls | 15 min default, single use | `ssh join.<host>`, then enter the code |
| **Resume lease** | Relay, on successful attach | Rotates every 5 min; valid until session end | Reconnect after a dropped connection without a new join token |
| **Observer token** | API (`POST /v1/sessions/{id}/observer-tokens`, new) | 1 h default, reusable until expiry | Read-only viewing |

- Tokens are 32 random bytes, stored only as hashes, bound to one session.
- **Single use means consumed on first successful attach.** A leaked, already-used join
  token is worthless. The legitimate participant keeps working through the resume lease.
- **SSH codes are short enough to type** (10 characters, Crockford base32, e.g.
  `7K9P-QJX4-WM`, about 50 bits), so the relay rate-limits attempts per source IP and
  locks a code after 5 failures.
- Applications keep their own long-lived, friendly invitation links and ask the API for a
  fresh join token only when the participant actually starts. The platform never contacts
  participants ([ADR 0009](../decisions/0009-participants-and-joining.md)).

### 5. Joining

The hosted link and the embedded terminal come first. Both draw the terminal with
[xterm.js](https://xtermjs.org), and their page is written in TypeScript; everything on the
server and in the sandbox is Go. SSH is later work.

**Embedded terminal.** The application's server creates a join token and passes
it to its page:

```html
<aw-terminal token="…"></aw-terminal>          <!-- web component; a React wrapper is also provided -->
```

The component opens `wss://relay.<host>/v1/attach` and sends the token in its first
message, never in the URL, so it can't end up in proxy logs or browser history. Tenants
register their allowed embed origins; the relay rejects WebSocket handshakes from any other
`Origin`.

**Hosted join link.** `https://join.<host>/j/<token>` serves a minimal page with the same
component. On first load the page swaps the token in the URL for a resume lease held in an
`HttpOnly` cookie and redirects to `/s/<session>`, so reloading or sharing the address bar
doesn't reuse the token.

**SSH (later).** `ssh join.<host>`. Any SSH key is accepted; the code is the credential. The relay
prompts for the code, then serves a Bubble Tea program: the agent's screen (rendered through
a terminal emulator) above a one-line status bar. On first attach, the relay binds the
session to that SSH public key, so the participant can reconnect with the same key without
a new code.

### 6. Session start and provisioning

```text
POST /v1/sessions            ─► session.created        (nothing provisioned yet, unless prewarm: true)
participant attaches         ─► provisioning starts; the stream shows progress:
                                  "Preparing workspace… cloning… installing dependencies"
                             ─► sandbox.ready
                             ─► session.started {expires_at}   (clock starts now)
                             ─► harness.started
```

- The clock starts when the participant can actually type, not when the link is created.
- `prewarm: true` on session creation provisions immediately, for setups with slow
  dependency installs. The clock still starts on attach.

### 7. Disconnects and reconnects

- When the controller disconnects, the agent keeps running and the clock keeps ticking.
  The relay records `participant.left {reason}`.
- Reconnecting with the resume lease (browser) or the bound SSH key restores control,
  with a screen snapshot (§8). The relay records `participant.reconnected`.
- If the participant never returns, the session ends at `expires_at` as usual.
- Revocation (`POST /v1/sessions/{id}:revoke`) closes every connection with `revoked` and
  destroys the sandbox.

### 8. Snapshots, not replays

A late observer or a reconnecting participant needs the current screen, not every byte
since the start. The relay feeds the output stream through a terminal emulator (a Go VT
library such as `charmbracelet/x/vt`; see open questions) and, on attach, sends:

1. a `snapshot` frame: the current screen contents, cursor and modes, rendered as escape
   sequences the client can apply to a fresh terminal;
2. then live output from that point on.

The same emulator renders the SSH view (§5).

### 9. WebSocket protocol (`/v1/attach`)

Binary frames carry terminal bytes; text frames carry JSON control messages.

| Direction | Message | Fields |
|---|---|---|
| client → relay | `hello` | `token` or `lease`, `role`, `cols`, `rows`, `client` (SDK version) |
| relay → client | `welcome` | `session`, `role`, `lease` (participant only), `cols`, `rows` |
| relay → client | `snapshot` | screen state as escape sequences |
| both | binary | terminal output (relay → client) or input (participant → relay) |
| client → relay | `resize` | `cols`, `rows` (controller only; ignored from observers) |
| relay → client | `status` | `remaining_s`, `tokens`, `token_budget`, `cost_usd`, `cost_budget`, `warnings[]` |
| relay → client | `state` | `preparing` (with progress text), `running`, `ended` |
| relay → client | `lease` | rotated resume lease |
| relay → client | `bye` | `reason`: `expired`, `revoked`, `moved`, `ended`, `error` |
| both | `ping` / `pong` | keepalive every 20 s |

Status comes from the session's ledger (`budget.consumed`, `session.started`), so the
participant sees the same numbers the gateway enforces. Warnings are sent at 80% and 95% of
budget, and at 10 and 2 minutes remaining.

### 10. Protecting viewers from the agent's output

The terminal output is written by an untrusted agent and shown to other people,
including reviewers. The relay filters output before fanning it out:

- **OSC 52** (write to the viewer's clipboard): stripped for everyone.
- **OSC 8** hyperlinks: passed to the participant, rendered as plain text for observers.
- Other OSC, DCS and APC sequences: allow-listed; unknown ones are dropped.
- Title changes are length-capped and plain-text only.

The embed SDK applies the same rules as a second line of defence.

### 11. Recording

- The relay writes the output stream to a per-session recording in
  [asciicast v2](https://docs.asciinema.org/manual/asciicast/v2/) format, alongside the
  ledger (not inside it, to keep the ledger small).
- The ledger records connection events and a pointer to the recording, so M2 timelines can
  align terminal output with model calls and commands.
- **Input is not recorded by default.** Output already shows what was typed at the prompt,
  and raw keystrokes can include things the participant didn't mean to keep (for example a
  personal password typed by mistake). Templates can opt in with `observers.record_input: true`.

### 12. Ledger events (additions to RFC 0002)

| Type | Payload |
|---|---|
| `participant.joined` | `{connection, transport: websocket\|ssh, client}` |
| `participant.left` | `{connection, reason}` |
| `participant.reconnected` | `{connection, transport}` |
| `participant.moved` | `{from, to}` (control taken by a new connection) |
| `observer.joined` / `observer.left` | `{connection, transport}` |
| `terminal.resized` | `{cols, rows}` |
| `join.rejected` | `{transport, reason: invalid\|used\|expired\|rate_limited\|origin}` |
| `recording.started` | `{path, format: "asciicast-v2"}` |

No event contains a participant's name, email or IP address in clear. Source IPs are kept
only as a salted hash, for abuse investigation.

### 13. Deployment (M1)

- One relay process per sandbox host, in the same binary as the control plane for M1
  (`aw serve`). It listens on HTTPS (WebSocket and hosted page) and SSH.
- TLS is required for any non-localhost listener.
- **The participant's browser must be able to reach `aw serve`.** The sandbox never accepts
  connections from outside; the relay is the only way in.

  | Where `aw serve` runs | Who can join |
  |---|---|
  | A server with a public address and a certificate | Anyone with the link |
  | The owner's machine, with a certificate ([RFC 0025](0025-serving-over-tls.md)) | People on the same network |
  | The owner's machine, behind a home or office router | People on other networks only through a VPN or tunnel the owner sets up |
- Multi-host later: a front door routes `/v1/attach` and SSH connections to the relay on the
  host that owns the session (by session ID). The protocol above doesn't change.

## Alternatives considered

- **Relay holds the PTY directly (`docker exec -it`, as in M0).** Simplest, but a relay
  restart or crash kills every running agent.
- **tmux or screen in the sandbox as the shim.** Mature, but brings its own key bindings
  (prefix keys) that participants trip over, and makes snapshots and role enforcement
  harder. A purpose-built shim is a few hundred lines.
- **Existing web terminals (ttyd, gotty).** No roles, credentials, snapshots or status; we'd
  end up replacing most of them.
- **WebRTC.** Lower latency peer-to-peer, but needs signalling and TURN infrastructure, and
  gains little for text terminals.
- **Browser only, no SSH ever.** Loses terminal-native users. SSH is kept in the design but
  comes later, because a browser needs nothing installed.
- **Several people typing.** Two people typing at once would mix their letters on one input
  line, and the record could not say who asked for what.
- **A relay hosted by the project.** Owners would have to trust a third party with their
  terminals, and the project would have a service to run.

## Security considerations

- The relay never sees provider keys; it only handles terminal bytes and ledger reads.
- Join tokens and SSH codes are single-use, short-lived, hashed at rest, and rate-limited.
- Embed origins are allow-listed per tenant; tokens never travel in URLs except the hosted
  link's first request, which is immediately exchanged.
- Observer input is dropped server-side; observers can't resize or signal.
- Dangerous escape sequences from the agent's output are filtered before reaching anyone (§10).
- The shim's socket is local to the sandbox and reachable only through the container runtime.

## Open questions

- **Owner taking control:** when it is built, does the participant get the keyboard back by
  themselves after a time, or only when the owner gives it back?
- Idle detection: should a session with no input for a long time pause or end early to
  save cost?

## Implementation status

Steps 1 to 4 were built on 2026-12-25: the shim, joining from a browser, watching, and the
embedded terminal. Joining over SSH followed on 2026-12-31.
[Sharing a session](../sharing-a-session.md) says how to use them. The owner taking control is not built. [ADR 0007](../decisions/0007-harness-owns-the-terminal-in-m0.md)
still describes `aw run`, which is unchanged.

Where the code differs from the design above, the code is right:

| Section | The design | What was built, and why |
|---|---|---|
| §2 | The shim is the container's main process | The session starts it with the sandbox's `exec`, after the setup commands, so no sandbox provider had to change |
| §2 | The relay attaches whenever it likes | The shim starts the agent only once the relay has attached, and refuses a second attach, so the agent cannot take the relay's place on its own terminal |
| §2 | An agent survives a relay restart | It survives a lost attach, which the relay makes again. It does not survive `aw serve` stopping: the session's gateway, budget and links live in that process. Surviving that needs sessions `aw serve` can pick up again, which is separate work |
| §4, §5 | `/j/<token>`, then a redirect | `/join/<session>#<token>`. A browser never sends what follows `#`, so the token is in no request line and no proxy's log. The page exchanges it for the cookie |
| §4 | The lease rotates every 5 minutes | It lasts until the session ends or a newer link is opened |
| §4 | Attempts are rate-limited | Not for these tokens: 32 random bytes cannot be guessed. An SSH code stops working after 5 wrong ones, whoever tried them, and its link still works. So there is nothing to count for each address |
| §5 | `ssh join.<host>`, then the code | `ssh <session>@<host>`, then the code. The session's name says which code is meant, so a guess is only ever at one session, and a fleet's server knows which machine to ask |
| §5 | The link and the code are two credentials | One invitation in two forms: once either is used, neither works |
| §5, §8 | Charm Wish, a Bubble Tea program, and a terminal emulator, with a status bar under the agent's screen | Go's own SSH library. The agent's output goes to the person's terminal as it is, with its colours, mouse and scrollback, and the time and budget are in the window's title. Drawing the screen again would need an emulator as good as their terminal |
| §3 | Observers can use SSH | A browser only, so far |
| §6 | Provisioning starts when the participant attaches | It starts when the session is created, which is then `waiting`; the clock starts at the join. `join_by` bounds the wait, and its outcome is `not_joined` |
| §8 | A terminal emulator makes a snapshot | Whoever connects is replayed up to the last 4 MB of output, with the terminal modes set before it. No emulator is needed, and scrollback comes with it |
| §9 | `status` carries warnings | The page marks the budget from 80% and the time from 2 minutes left |
| §10 | Links pass to the participant; titles are shortened | Neither passes to anyone. Of the sequences that carry a string, only those for colours do |
| §12 | `participant.moved`, `terminal.resized` | `participant.left` with reason `moved`; sizes are in the recording |

**How the SSH side works.** It is a page to the rest of the service: it opens the WebSocket a browser opens, on a connection inside the process. So the relay decides who may type, and a fleet's server passes it on to the worker as it does a page. Three things are its own:

- **Coming back.** The relay keeps the fingerprint of the SSH key that used the code. Whoever proves to hold that key connects again without a code, also after `aw serve` was restarted. Someone without a key can join, and needs a new code to come back.
- **Old questions.** An agent asks a terminal things, such as where the cursor is, and the terminal answers as if someone typed. A replay holds the old questions. So the service asks one of its own after a replay, and drops what comes before the answer to it.
- **Leaving the terminal as it was.** When the session ends, the mouse, the second screen and the title are put back.

It has a terminal and nothing else: no commands, no files, no forwarding.

It was tried with OpenSSH, OpenCode and Docker: joining, a dropped connection, a restart of `aw serve`, and the end.

**Claude Code's first run.** Started for a person for the first time, Claude Code checks that it
can reach `api.anthropic.com` itself, and exits when it cannot, as in a sandbox. The session
now answers its first-run questions beforehand, inside the sandbox. This was found by the
browser check below. `aw run` with a terminal starts Claude Code the same way, so it is given
the answers too.

**Checked with:** tests in `internal/relay`, `internal/shim` and `internal/controlplane`; and,
by hand on 2026-12-25, Chromium against `aw serve` with Docker: joining, typing, watching, a
refused paste, resizing, a closed tab opened again, a used link, the recording, real Claude
Code (2.1.346) in another site's page, its attach process killed, a reply from a stand-in
model provider with its cost shown on the page, and a revoke. Not checked: Firefox, Safari,
Apple's containers, a real model provider, and use over the internet.
