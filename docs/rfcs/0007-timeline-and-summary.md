# RFC 0007: Timeline and summary

- **Status:** Draft
- **Created:** 2026-12-28
- **Component:** `internal/replay`, `internal/gateway`, `internal/session`, `internal/controlplane`, `internal/tui`, `cmd/aw`
- **Related:** [RFC 0002](0002-event-ledger.md) (the record), [RFC 0003](0003-model-gateway.md) (the gateway), [RFC 0004](0004-platform-api-and-sdks.md) (the API), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [M2](../milestones/m2-evidence.md)

## In short

After a session, its owner wants to know what happened. Today the answer is a long list of raw events: model calls, tokens, network addresses. It does not say what the agent was asked, what it ran or which files it changed.

This adds two views of a session:

- **A summary:** one screen. How it ended, what it cost, which files changed, what was blocked.
- **A timeline:** the story in order, one line for each thing that happened.

Every line says **how we know it**. Some things `aw` saw itself. Others it was only told by the sandbox, where the agent could have made them up.

**A picture of it.** `aw` is the guard at the door of a locked room, and the agent works inside. The guard sees everything that passes the door, and can compare the room before and after. What happened inside in between, the guard has only the worker's word for. A good report keeps the two apart.

## What it looks like

An invented example of `aw summary`:

```text
Fix the login bug                                   completed in 12m 04s

  Asked       "Please fix the login bug and run the tests"
  Model       claude-sonnet-5, 31 calls, $0.84 of $5.00
  Files       2 changed, 1 added
                changed  src/login.go
                changed  src/login_test.go
                added    notes.md
  Agent       9 commands, 2 of them test runs; 14 other tool calls
  Blocked     1 connection, to example.com
  Not known   whether 1 command worked: the agent's report does not say
```

And of the timeline:

```text
  00:00  seen  asked     "Please fix the login bug and run the tests"
  00:09  seen  reading   src/login.go
  01:12  seen  command   go test ./...
  01:15  told            └ failed, code 1
  02:40  seen  editing   src/login.go
  03:02  seen  blocked   example.com
  12:04  seen  files     2 changed, 1 added
```

"Seen command" means that `aw` saw the model **ask** for the command. That it then failed is what the sandbox said.

## Words used here

| Word | What it is |
|---|---|
| **Ledger** | The session's record: a list of events in a database, which the agent cannot write to |
| **Gateway** | The part of `aw` that every model call passes through |
| **Tool call** | The model asking the agent program to do something: run a command, write a file |
| **Tool result** | What the agent program tells the model came of it |
| **Harness** | The agent program, such as Claude Code |

## What we can know

There are three places to learn from, and they are not equally good.

| Where | What it gives | Can the sandbox fake it? |
|---|---|---|
| What `aw` does itself | Start, end, cost, limits, network, people joining, calls to tool services | No |
| **The workspace, before and after** | Which files in it were added, changed or deleted | No. It can choose what to write, but not hide that it did |
| **The model's answers** | Each tool call the model asked for | Not the call itself: it comes from the provider, through the gateway. But being asked for is not being run |
| **What the sandbox sends the model** | Tool results, and a prompt typed in a terminal | **Yes** |

The last row matters. A command in the sandbox can call the gateway itself, with the session's own token, and send a conversation that never took place. So those lines are marked `told`. It could also talk the model into asking for a command that nobody then runs. So a line that says `seen command` means "asked for", and never "ran".

Some things are in none of these, and the timeline will not pretend otherwise:

- a command a person types straight into a shell. In a shared session the terminal's recording shows it;
- what a script does when it runs;
- a file that was made and deleted again within one turn;
- a file outside the workspace, such as in the sandbox's `/tmp` or home folder. It is gone with the sandbox.

**We tested what model calls really say** (2026-12-28, five agents in Docker with a stand-in model: [`bench/timeline-traffic`](../../bench/timeline-traffic/README.md)). Each agent wrote a file and ran a command that failed with code 3.

| Agent | Tool calls readable? | Did it say that the command failed? |
|---|---|---|
| Claude Code, pi, Kodelet | Yes | Yes, in a field of its own and in the text |
| goose | Yes | Only in the text |
| OpenCode | Yes | **No. It looks like a success** |

So the timeline has three answers to "did it work?": yes, no, and **not known**. It never turns silence into a success.

## Design

### 1. Files: compare before and after

`aw` lists the workspace when the set-up commands have finished, just before the agent starts. It does so again when the agent has stopped. The difference is recorded as one event:

```json
{"type":"files.changed","data":{"turn":1,"added":1,"modified":2,"deleted":0,
 "files":[{"path":"src/login.go","change":"modified","bytes":2210,"sha256":"…"}],"left_out":0}}
```

- **It works with every sandbox.** Each provider already leaves the final files in the workspace folder on `aw`'s side, also for a sandbox on another machine. Nothing in `internal/sandbox` changes.
- **By content, not by date.** The agent can set a file's date, so each file is hashed: a fingerprint that changes when the content does. This took 0.8 seconds for 12,000 files (125 MB) and 1.0 second for 5,200 files (625 MB) on one Mac, the first time. The clock has not started while the first list is made.
- **Links are not followed.** A link the agent made could lead out of the workspace. It is listed as a link, with where it points.
- **`.git` is left out,** as it changes with every Git command. What `.gitignore` names is **not** left out: the agent could write itself out of the list.
- **At most 2,000 files are named.** The counts are always complete, and `left_out` says how many names are missing. The summary groups files in the same folder, so that an `npm install` is one line.
- **A warm session** is compared after each turn.
- **The first list is kept in the session's folder,** so that a shared session picked up after a restart (RFC 0034) can still be compared.
- **When the last files did not come back** from a sandbox on another machine, there is no event, and the summary says so.

### 2. Tool calls: read them in the gateway

The gateway already reads each answer as it passes, to count tokens. It will note the tool calls in it too, and look for their results in the next request.

| New event | When | Data | Marked |
|---|---|---|---|
| `tool.requested` | The model asked for a tool | `{call, id, tool, kind, content?}` | seen |
| `tool.reported` | The sandbox said what came of it | `{call, id, worked, exit_code?, bytes, content?}` | told |

- **`kind`** puts the agents' different names under one: `command`, `read`, `edit`, `search`, `subagent`, `service` or `other`. A table for each harness holds the names. A name that is not in it is `other`, never dropped.
- **`worked`** is `yes`, `no` or `unknown`, as measured above. A table for each harness says how to tell. OpenCode's is `unknown`, unless it reports an error.
- **Each result once.** A request repeats the whole conversation so far. The gateway remembers the calls it has seen with no result yet, and looks only for those. A result for a call the model never made is not recorded as one. It is counted, and the summary says that it happened.
- **Nothing waits for this.** Bytes pass on as before. A reply the gateway cannot read is passed on and charged as today.

RFC 0002 set aside the names `model.response`, `tool.executed`, `command.executed`, `file.modified`, `test.executed` and `git.commit` for this. These events replace them: "executed" claims more than anyone outside the sandbox can know.

### 3. What was said: kept only when the owner asks

Prompts, commands and results can hold private things: a password in a command, a customer's data in a file. The ledger has none of this today, and should not start to by surprise.

```yaml
evidence:
  content: true      # keep what was asked, run and answered. Off unless this is true
```

| | `content` left out | `content: true` |
|---|---|---|
| Files changed: names, sizes, fingerprints | Yes | Yes |
| Tool calls: kind, time, whether they worked | Yes | Yes |
| The command itself, the file it read, the prompt, the agent's words, results | No | Yes |

- **It is kept beside the ledger, not in it:** in `content.jsonl` in the session's folder, readable by the owner's account only. The event has its fingerprint. The content can then be deleted while the record stays whole and can still be checked.
- **At most 64 KB for each piece and 64 MB for a session.** Anything longer is cut, and marked as cut.
- **We do not claim to remove secrets.** A filter finds the passwords that look like passwords and misses the others. Whoever turns this on should treat the file as private.
- **The person in a shared session is told,** on the page, that what they write is kept.

A headless session's prompt and output are already files in the session's folder. That stays as it is.

### 4. The timeline

The timeline is worked out from the ledger each time it is read, as a session's state is today. Nothing new is stored for it, so a better timeline also works for old sessions.

```json
{"seq":14,"time":"…","turn":1,"kind":"command","basis":"seen",
 "text":"go test ./...","label":"test",
 "result":{"basis":"told","worked":"no","exit_code":1}}
```

- **`seq`** is the event it came from, so every line can be checked against the record.
- **`kind`** is one of `asked`, `said`, `command`, `read`, `edit`, `search`, `subagent`, `service`, `files`, `blocked`, `limit`, `person`, `session`, `other`.
- **`label: test`** marks a command that starts like a known test tool: `go test`, `cargo test`, `npm test`, `pytest` and so on. It is a guess from the words, for finding things quickly. It needs the command, so there is none without `content`.
- **What was typed** in a shared session is marked `told`. Agents add text of their own to it: goose adds the time, Claude Code adds notes. The known additions are taken off.
- **Side work is left out:** OpenCode, for one, asks the model for a title in a call that offers no tools. It still counts in the cost.

### 5. Where to read them

| For | Command or address |
|---|---|
| A person | `aw summary <id>`, and `aw replay <id>` to move through the timeline with the arrow keys |
| An application | `GET /v1/sessions/{id}/summary` and `GET /v1/sessions/{id}/timeline?after=&limit=&turn=` |
| The SDKs | `Summary` and `Timeline` in Go, `summary` and `timeline` in Rust |

They work while a session runs, too. Text that came from the sandbox is shown as plain text, with control characters removed: it could otherwise move the cursor and draw over a line in the terminal. The API marks it with `basis`, so an application knows to be as careful.

The summary has facts and counts, and **no opinion**: no score, no "suspicious". What a fact means is for the application to say ([ADR 0008](../decisions/0008-standalone-open-source-platform.md)).

### 6. Tests that can be trusted

"The agent says that the tests pass" is weak evidence. The owner can have `aw` run a command itself once the agent has stopped:

```yaml
evidence:
  checks: ["go test ./..."]
```

- `aw` runs each one in the same sandbox, with nothing of the agent's still running, and sees the exit code itself. It records `check.ran {command, exit_code, seconds}`. The model cannot be called then.
- Each has 5 minutes, outside the session's clock.
- **It has a limit, which the documentation must state.** The sandbox is the one the agent worked in. The agent could have changed the tests, or the test tool. The list of changed files shows the first. Only a fresh sandbox would rule out the second.

## Alternatives considered

- **Ask the harness for its own log.** Each has another format, and the agent can write to the file. The model's answers are the same facts from a better place.
- **Watch every program from below the sandbox,** in the machine's kernel. It would see what scripts do as well. But it needs full rights over the machine, and does not work alike with Docker on a Mac, Apple containers, gVisor and AWS. It could be added for one kind of sandbox later, as a further source.
- **Hooks in the harness,** as RFC 0027 has for checking commands. They run inside the sandbox and only some agents have them.
- **Watch files as they change.** It shows the order of edits. But it works only where `aw` and the sandbox share a disk, and misses events when many files change at once. The timeline has the order from the tool calls.
- **Have a model write the story.** It would read well, cost money, and sometimes be wrong. This is evidence. An application can do it on top.
- **Content in the ledger.** Deleting it would then break the record.

## Security considerations

- **A sandbox that lies** can fake prompts and results. Both are marked `told`. It cannot hide a tool call that the model made, a changed file in the workspace, a blocked connection or a cost.
- **A sandbox that floods.** Pieces and sessions have size limits, and the list of files too. A name in the list is at most 4 KB, as the file system has it.
- **Files made as traps.** `aw` only reads the workspace, never runs anything in it, and does not follow links. This is also why commits are not listed: running `git` on a folder that the agent wrote can start programs that its settings name.
- **Kept content** is the most private thing `aw` would have on disk. It is off by default for that reason.

## Building it

Each step is a pull request that is useful by itself.

1. **Files and the summary.** The comparison, `files.changed`, `aw summary` and its address in the API. It answers "what did it change and what did it cost" for all five agents.
2. **Tool calls and the timeline.** The gateway's two events, the tables for each harness, `aw replay`, the API and SDKs. Without content, it shows kinds and times.
3. **Content.** The setting, the file, and the notice on the page. The timeline now shows commands and words, and marks test runs.
4. **Checks.** The owner's own commands after the agent.

The fourth goal of M2, a ledger that shows when someone has changed it, is a separate piece of work under RFC 0002.

## Open questions

For the maintainer to decide. The design above follows the recommended answers.

1. **Should content be off unless the owner asks?** Recommended: yes. A timeline without it says less: "ran a command", not which. But nobody's private text is kept by surprise.
2. **Should the checks of step 4 be part of this?** Recommended: yes, and last. It is the only way here to know that tests pass without taking the agent's word.
3. **Should it show the changed lines, not only the changed files?** Recommended: later. It needs a copy of each file from before, and that is content too. For a Git repository, the owner can run `git diff` in the workspace.
4. **M2 says that test runs are "captured from the sandbox, not self-reported".** Recommended: change that goal to say that file changes and the owner's checks are seen by `aw`, and that everything the sandbox reports is marked so. The first wording promises more than every sandbox can give.

## Implementation status

Nothing is built. The measurements in [`bench/timeline-traffic`](../../bench/timeline-traffic/README.md) are done.
