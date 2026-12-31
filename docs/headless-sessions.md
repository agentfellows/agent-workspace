# How a headless session works

Status: living document · Last updated: 2026-12-25
Related: [RFC 0008](rfcs/0008-headless-sessions.md) (the design), [ADR 0007](decisions/0007-harness-owns-the-terminal-in-m0.md) (interactive sessions), [RFC 0003](rfcs/0003-model-gateway.md) (the gateway), [How the edge works](edge.md)

A picture-first explanation of a session with nobody at a terminal: a prompt goes in, the
agent works, a result and an outcome come out. Everything shown here is built and was
checked with real Claude Code in Docker against a real provider on 2026-10-04. The ledger
lines below are from those runs. They were made before the edge existed, which is why they
show `policy.unenforced: network.egress`; with the edge that line is gone and
`network.*` lines appear instead.

## 1. The picture

```text
   YOUR PROGRAM OR SHELL                     THE MACHINE RUNNING aw
   ─────────────────────                     ──────────────────────

   aw run -f job.yaml \                      ┌──────────────────── aw ────────────────────┐
      --prompt "Summarise the issues" ─────► │                                            │
                                             │  1. read the manifest, check permissions   │
                                             │  2. save the prompt   → prompt.txt         │
                                             │  3. start the sandbox and the gateway      │
                                             │                                            │
                                             │   ┌─────── SANDBOX ───────┐                │
                                             │   │ claude --print        │  model calls   │
                                             │   │   prompt on stdin ──► │ ─────────────► GATEWAY ──► provider
                                             │   │   works in /workspace │  budget, clock │
                                             │   │   stdout ──────────┐  │                │
                                             │   └────────────────────┼──┘                │
                                             │                        ▼                   │
                                             │  4. copy output   → harness.out, your stdout
                                             │  5. decide the outcome from the record     │
                                             └──────────────────────┬─────────────────────┘
                                                                    │
   ◄──────────────── the result on stdout,  and an exit code: ──────┘
                     0 completed · 10 harness failed · 11 budget · 12 expired · 130 cancelled
```

Three things to take from it:

- **Nobody is asked anything.** The prompt arrives on the harness's stdin and the harness
  runs to the end on its own.
- **The exit code is the answer to "did it work".** A caller does not have to read the
  ledger to tell a finished job from one that was cut short.
- **The outcome is decided by `aw`, not by the agent.** "Over budget" comes from the gateway
  having refused a request, not from anything the harness printed.

## 2. Interactive and headless, side by side

| | Interactive | Headless |
|---|---|---|
| Started with | `aw run -f m.yaml` | `aw run -f m.yaml --prompt "..."`, `--prompt-file`, or a prompt piped to stdin |
| Who drives | You, typing in the harness's terminal | The prompt, then the agent alone |
| Harness command | `claude` | `claude --print --output-format <text, json or stream-json>` |
| Questions the harness asks | You answer them | Denied, unless `agent.permissions` says otherwise |
| Output | On your terminal | `harness.out` and your stdout |
| How it ends | You quit, or a limit stops it | The harness exits, or a limit stops it |
| Result for a caller | Read the ledger | The exit code, then `harness.out` |

Claude Code, OpenCode, pi, Kodelet, goose and Codex can run headless ([RFC 0012](rfcs/0012-thin-harnesses.md), [RFC 0021](rfcs/0021-kodelet-harness.md), [RFC 0030](rfcs/0030-goose-harness.md), [RFC 0038](rfcs/0038-openai-models-and-codex.md)).
All but Claude Code need `agent.model`. Asking for another harness headless is refused before
anything is created.

## 3. A session that completes, step by step

The prompt was `Run 'uname -s' and reply with only its output.` The whole session took six
seconds.

```text
 aw (control plane)                       gateway                          what you see
 ──────────────────                       ───────                          ────────────
 session.created     mode: headless
 sandbox.ready
 session.started     expires in 15m
 harness.started     argv: claude --print --output-format text
                           --dangerously-skip-permissions
                     prompt_bytes: 46, prompt_sha256: bd5a6ec4…
                                          model.request   asked for claude-opus-5-5
                                          budget.consumed served by deepseek-v4-pro
                                                          20,066 tokens   $0.02666
                                          model.request
                                          budget.consumed 113 tokens      $0.00103
                                                          (19,968 read from cache)
 harness.exited      code 0                                                Linux
 session.ended       outcome: completed                                    exit code 0
                     2 requests, 20,179 tokens, $0.02769
 sandbox.removed
```

The ledger keeps the prompt's size and fingerprint, never its text. The text is in
`prompt.txt`, beside it.

## 4. Four ways a session ends that is not "completed"

### The budget runs out

Manifest budget `cost_usd: 0.25`. The prompt asked for several tool calls in a row.

```text
 gateway   budget.consumed   request 1   total $0.208
 gateway   budget.consumed   request 2   total $0.218
   …                                     …
 gateway   budget.consumed   request 6   total $0.260   ← started below $0.25, finished above
 gateway   budget.exhausted
 gateway   gateway.rejected  "cost budget exhausted ($0.26/$0.25)"   ← request 7 never left
 aw        harness.exited    code 1
 aw        session.ended     outcome: budget_exhausted                exit code 11
```

The check happens before a request is forwarded. A request that starts under the limit is
allowed to finish, so a session can end a little over its budget, by at most what was
already in flight.

(These dollar figures are from before prices came from the shared table, when DeepSeek was
charged a fallback rate. See [How pricing works](pricing.md).)

### The clock runs out

Manifest `duration: 6s`.

```text
 gateway   budget.consumed   request 1
 gateway   budget.consumed   request 2
 gateway   model.request     request 3 starts …
 aw        session.expired                           ← at 6 seconds
 aw        harness.exited    code -1                 ← the sandbox was stopped
 aw        session.ended     outcome: expired        exit code 12
```

Request 3 was cut off mid-flight and has no `budget.consumed` line. That has changed since
this run: every call that reached the provider is now charged. The session's end waits up to
3 seconds for the provider's count. Without one, the call is charged by estimate, and its
`budget.consumed` line says `usage_estimated`.

### The harness fails

The harness exits with a non-zero code for its own reasons: `outcome: harness_failed`,
exit code 10.

### The session cannot start

A manifest with `permissions.mode: full` run with `--sandbox=none`:

```text
 aw   session.created
 aw   session.ended   outcome: error
                      agent.permissions.mode "full" needs a sandbox that
                      isolates the filesystem; "none" does not
```

Exit code 1. Nothing ran, and nothing was charged.

## 5. All the outcomes

| Outcome | What happened | Exit code |
|---|---|---|
| `completed` | The harness exited 0 | 0 |
| `error` | The session could not be run | 1 |
| `harness_failed` | The harness exited non-zero | 10 |
| `budget_exhausted` | The gateway refused at least one request over budget | 11 |
| `expired` | The duration ran out | 12 |
| `interrupted` | You pressed Ctrl-C | 130 |

`budget_exhausted` is decided by a refusal, not by the harness's exit code. A session whose
last allowed request used up the budget, and which then finished normally, is `completed`.

## 6. What the agent may do: `agent.permissions`

```yaml
agent:
  harnesses: [claude-code]
  permissions:
    mode: full                    # default | full
    allow: ["Read", "Bash(git *)"]
    deny: ["Bash(curl *)"]
```

| You write | Claude Code gets | Effect headless |
|---|---|---|
| nothing, or `mode: default` | no extra flags | Anything that needs a yes is denied, including writing files |
| `mode: full` | `--dangerously-skip-permissions` | It never asks. Refused with `--sandbox=none`. At a terminal, Claude Code's own warning about this mode is left out, since its first choice ends the session |
| `allow: [...]` | `--allowedTools ...` | These tools never ask |
| `deny: [...]` | `--disallowedTools ...` | These tools are refused |

These are the harness's own rules, applied inside the sandbox. They shape what the agent
does. They are not the boundary. The boundary is the sandbox, the edge and the gateway, all
outside it ([ADR 0004](decisions/0004-enforce-boundaries-outside-the-harness.md)). That is
why `full` is fine in a sandbox and refused without one.

## 7. What is left behind

```text
~/.agent-workspace/aw.db          the record of every session, written only by aw and the gateway
~/.agent-workspace/sessions/<ID>/
├── prompt.txt       the prompt as given (owner-only permissions)
├── harness.out      everything the harness printed to stdout
├── harness.err      everything it printed to stderr
└── workspace/       the agent's files, for a session without a named workspace
```

| File | Written by | Trust it? |
|---|---|---|
| The ledger (`aw.db`, read with `aw events <ID>`) | `aw` and the gateway | Yes. The agent cannot write to it |
| `prompt.txt` | `aw` | Yes. Its fingerprint is in the ledger |
| `harness.out`, `harness.err` | The agent | No. It is the agent's own account |
| `workspace/` | The agent | No |

One real example of why: asked which model it was, the agent answered "Claude Opus 5.5"
while DeepSeek served every request. Only the ledger's `budget.consumed` lines say which
model really answered.

## 8. What a headless session does not do

- **Six harnesses.** Claude Code, OpenCode, pi, Kodelet, goose and Codex; others are refused headless.
- **A model call cut off by the session's end may be an estimate.** When the provider has not
  counted it within 3 seconds, the totals hold a guess that errs on the high side
  ([RFC 0003](rfcs/0003-model-gateway.md)).
- **A killed `aw` leaves the sandbox running** with the workspace mounted. See
  [Workspace lifecycle](workspace-lifecycle.md) for how to clean it up.
- **The clock pauses while the machine sleeps.** Go measures the session's deadline on a
  clock that stops during system sleep. On 2026-10-05 a five-minute session on a laptop
  whose lid was closed ended after 51 minutes of wall-clock time, while `expires_at` in its
  record said five. A server that does not sleep is not affected. A later fix could also
  check the wall clock.
- **Over budget looks like a login error to the agent.** Claude Code reports the gateway's
  refusal as "Failed to authenticate". The ledger and the exit code say what really
  happened.

## 9. See it yourself

```sh
make build image

# One job, one answer, an exit code.
aw run -f examples/manifests/headless.yaml \
   --prompt "Run 'uname -s' and reply with only its output."
echo "exit code: $?"

# The same, with a prompt from a file and structured output.
aw run -f examples/manifests/headless.yaml --prompt-file task.md --output-format json

# What happened, from the record.
aw sessions
aw events <ID>
ls ~/.agent-workspace/sessions/<ID>/
sqlite3 ~/.agent-workspace/aw.db "SELECT type, COUNT(*) FROM events GROUP BY type"
```
