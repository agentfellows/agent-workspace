# RFC 0032: Warm sessions

- **Status:** Accepted · built
- **Created:** 2026-12-17
- **Component:** `internal/manifest`, `internal/session`, `internal/sandbox`, `internal/gateway`, `internal/controlplane`, `sdk/go`, `sdk/rust`
- **Related:** [RFC 0018](0018-session-inputs.md) (session inputs), [RFC 0019](0019-talk-sessions.md) (talk sessions), [RFC 0023](0023-a-sessions-skills.md) (session skills)

## Summary

A headless session whose manifest has `warm` stays `idle` after its harness exits instead of ending: its sandbox, workspace and files are kept, and nothing in it runs. `POST /v1/sessions/{id}/turns` gives it another prompt with a manifest of its own, and the harness is started again in the same sandbox under that turn's budget, time limit, inputs, skills and tool tokens. The session ends when its quiet time or its life runs out, when a turn does not complete, or when its owner ends it. An application that runs one person's conversation as several sessions spares each reply the sandbox's start, the workspace's preparation and the setup commands, and finds the files the reply before left.

## Motivation

Every session starts a sandbox, prepares its workspace (a repository cloned), runs the manifest's setup commands and fetches its inputs and skills, and removes all of it when the harness exits. An application that answers each message of a conversation with a session pays all of that before every reply, and loses what the last reply made: a file written, a package installed, a repository checked out.

AgentFellows' control plane keeps a conversation's sandbox for a few minutes of quiet between its runs (its RFC 0069). It keeps the conversation itself and gives each run its whole prompt, so agent-workspace needs no harness's own session kept, only the sandbox, and a way to start the harness in it again.

## Design

### 1. The manifest

```yaml
warm:
  quiet: 5m    # how long the session stays idle with no turn
  life: 1h     # how long after its first turn it may take one
```

`warm` is allowed only on headless sessions in a sandbox: it is refused on a talk session (RFC 0019), which has no sandbox to keep. `quiet` is from 1 minute to 30, `life` from `quiet` to 24 hours. A manifest without `warm` runs as today.

### 2. States

```
running ──(turn completed)──▶ idle ──(POST …/turns)──▶ running
   │                            │
   └──(turn not completed)──▶ ended ◀──(quiet, life, end, workspace, stopped)
```

The first turn is the session itself, from `POST /v1/sessions`. When its harness exits with the outcome `completed`, a warm session goes `idle`; any other outcome ends it as today, so a sandbox whose turn failed, expired, ran out of budget or was revoked is never used again.

A session's `status` takes a third value, `idle`, beside `running` and `ended`. It gains `turns` (how many have started), `idle_until` (when its quiet time runs out, while idle) and `life_ends_at`.

### 3. A turn

`POST /v1/sessions/{id}/turns`, with the body of `POST /v1/sessions` (`manifest`, `prompt`, `output_format`) and an `Idempotency-Key`, as for a session. It answers 201 with the session, now `running`, or:

- **409 `conflict`** when the session is running or ended, or its life has run out;
- **422 `turn_mismatch`** when the turn's manifest differs from the session's in anything but `name`, `budget`, `duration`, `inputs`, `skills` and each tool service's `token`, naming the first field that does. The harness, agent, image, workspace, network, setup and tool services' names and addresses are the session's: they shaped its sandbox, and a turn cannot change them.

A turn then, in order:

1. clears the session's inputs and skills folders and fetches the turn's into them (RFC 0018, RFC 0023), so a turn has only its own;
2. configures the gateway for the turn: its budget, its deadline counted from the harness's start, and its tool services' tokens, the caller's for that turn;
3. starts the harness, as the first turn did, with the turn's prompt on stdin.

The setup commands are not run again. The sandbox's environment is the session's, its token included; the token is good only while a turn runs (section 5).

A warm session's inputs and skills folders are made, and mounted in the sandbox, when it starts, even if its first turn has none, so a later turn can be given some.

### 4. The record

- **Events.** A turn's events lie between its `turn.started` (its number, its prompt's size and SHA-256, its manifest's budget and deadline) and its `turn.ended` (its outcome, exit code and totals, as `session.ended` has them). The first turn's are those of the session as today. `GET /v1/sessions/{id}/events?turn=N` returns one turn's.
- **Output.** The first turn's prompt, output and errors are where a session's are; each later turn's under `turns/N/` in the session's folder. `GET /v1/sessions/{id}/output?turn=N` returns one turn's, the latest by default; with `follow=1`, events and output by turn end when the session is idle after that turn.
- **Totals.** `turn.ended` has the turn's; the session's `totals` are every turn's together.
- **The end.** `session.ended` has the last turn's outcome when that turn ended the session. A session that ends while idle ends with the outcome `idle_ended` and a `reason`: `quiet`, `life`, `end`, `workspace` or `stopped`.

### 5. Between turns

When a turn's harness exits:

- **Every process the turn started is stopped,** the harness's and any its agent left running, so nothing runs while the session is idle. `sandbox.Instance` gains `Stop(ctx)`: with Docker and Apple's containers it stops every process in the container but its first; with `none`, every process in the harness's process group.
- **The gateway refuses every request** with the session's token, to the model or a tool service, until the next turn starts.
- **The sandbox, its workspace and its files are kept,** with what the agent installed.

### 6. The end

A warm session ends when:

- **its quiet time runs out** with no turn (`quiet`);
- **its life runs out** while idle (`life`); a turn running then finishes first;
- **its owner ends it:** `POST /v1/sessions/{id}/end`, which ends an idle session, and answers 409 for one that is running, which is revoked as today (`end`);
- **another session needs its named workspace:** a session that asks for a workspace an idle session holds ends that session first, instead of waiting (`workspace`);
- **the service stops:** `aw serve` ends its idle sessions as it stops (`stopped`).

Ending removes the sandbox, removes the inputs and skills, and hands the named workspace back, in the order a session ends today.

### 7. The SDKs

The Go SDK gains `CreateTurn`, `TurnOutput` and `EndSession`; the Rust SDK `create_turn`, `turn_output`, `follow_turn`, `wait_turn` and `end_session`. `Session` gains `turns`, `idle_until`, `life_ends_at` and `reason`.

## Alternatives considered

- **Keep the harness running and give it the next prompt.** Claude Code takes prompts as a stream of JSON, OpenCode and pi run as servers, the others do not: one way for each harness. Each turn would also carry everything the harness kept from the turns before, which its application may not want (the control plane's RFC 0069 decided against it).
- **Resume the harness's own session** with its `--resume` flag, each harness's own: possible later, as an option on a turn; the application that wants it can ask for it then.
- **A pool of fresh sandboxes started ahead of sessions:** spares the sandbox's start, not the workspace's preparation, the setup or the files, and costs a sandbox kept for no one.
- **A snapshot of the sandbox, restored for the next turn:** keeps the files without a sandbox kept, but each provider snapshots differently or not at all, and restoring takes longer than an idle sandbox's next turn.

## Security considerations

- **Files carry from turn to turn.** That is the point, and also what an earlier turn read from outside: a page saved, a script downloaded. The application decides what a later turn may do knowing that; the control plane treats every turn after one that read outside content as having read it.
- **A process left behind** by an agent could act between turns or in the next. Section 5 stops every process at a turn's end, and the gateway refuses the session's token while it is idle.
- **The session's token** stays in the sandbox for its life; it reaches the model and the tool services only during a turn, under that turn's budget and deadline. A tool service's own token changes each turn, through the turn's manifest, and is held by the gateway outside the sandbox.
- **A turn cannot widen the sandbox:** its image, network, harness and agent settings are the session's (section 3).
- **An idle sandbox holds memory and a workspace.** `quiet` and `life` bound how long; the owner can end it at any time, and a session that needs its workspace ends it.

## Decided

On 2026-12-17: the names are `warm`, `quiet` and `life`; a turn that does not complete ends the session, so a sandbox in an unknown state is never used again.

## Implementation status

Built on 2026-12-17, both steps:

1. **The manifest and the session:** `warm`, `manifest.TurnMismatch`, the turn loop in `session.Run` with a gateway for each turn behind one listener, `sandbox.Instance.Stop` (`kill -9 -1` in Docker and Apple's containers, the harness's process group with `none`), the gateway's idle state, which still takes the edge's reports. Tests in `internal/session`: a second turn reads the file the first wrote, a process the first left running is gone, the token is refused while idle, the session ends when `quiet` runs out, and a failing turn ends it.
2. **The service and the SDKs:** the routes, `?turn=N` on events and output, `idle_ended` with its reason, the workspace given way, repeated turns answered from `turn.started`. Tests in `internal/controlplane`, and a contract test in the Rust SDK against `aw serve --sandbox none`.
