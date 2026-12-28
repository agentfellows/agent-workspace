# Workspace lifecycle

Status: living document · Last updated: 2026-10-04
Related: [RFC 0009](rfcs/0009-persistent-workspaces.md), [RFC 0008](rfcs/0008-headless-sessions.md), [ADR 0010](decisions/0010-sandbox-interface-free-of-docker-assumptions.md)

What a workspace is, where its files are at each moment, and what happens to it when a
session starts, ends or fails. It describes the local core as built. The normal path, the
busy case and the killed-process case were checked with real sessions on 2026-10-04. The
other failure cases in section 5 follow from the code and its tests.

## 1. Two kinds of workspace

The workspace is the folder the agent works in. Inside the sandbox it is always
`/workspace`. What differs is where that folder lives on the control plane's machine and how
long it lasts.

| | Per-session workspace | Named workspace |
|---|---|---|
| In the manifest | no `workspace.name` | `workspace.name: writer-1` |
| Lives at | `$AW_HOME/sessions/<ID>/workspace/` | `$AW_HOME/workspaces/writer-1/files/` |
| Created | at the start of every session | the first time a session names it |
| Starts with | nothing, or a fresh clone | whatever the last session left |
| Belongs to | that one session | the name. Any session may use it, one at a time |
| After the session | stays in the session's folder, never reused | handed back, ready for the next session |

The rest of this page is about named workspaces.

## 2. The states of a named workspace

```text
                  first session names it
   (does not ──────────────────────────────►  CREATING
     exist)                                      │  │
        ▲                                        │  │ clone or setup of the
        │            creation failed             │  │ empty folder succeeded
        └────────────────────────────────────────┘  │
          nothing is left behind                    ▼
                                    a session    ┌──────┐   that session ends,
                                    names it     │      │   by any route
                             FREE ─────────────► │IN USE│ ─────────────────► FREE
                               ▲                 │      │
                               │                 └──────┘
                               │                    │
                               │   another session names it while IN USE:
                               │   refused, the holder is unaffected
                               └────────────────────┘
```

| State | Meaning | `aw workspaces` shows |
|---|---|---|
| does not exist | No session has named it yet | not listed |
| CREATING | Being filled for the first time | not listed |
| FREE | Exists, no session holds it | `free` |
| IN USE | One session holds it | `in use` |

There is no "deleted" state. A workspace exists until someone removes its folder.

## 3. One session, step by step

`aw run -f m.yaml --prompt "..."`, where `m.yaml` has `workspace.name: writer-1`.

```text
 control plane (aw)                    workspace store                 sandbox
 ──────────────────                    ───────────────                 ───────
 1. read and validate the manifest
    name must be a-z 0-9 . _ -
    ├─► session.created {workspace: writer-1}

 2. ask for writer-1 ───────────────►  lock writer-1
                                       ├─ held by another session?
                                       │    yes ► refuse (step 2a)
                                       ├─ first time?
                                       │    yes ► create files/, clone the
                                       │          repository if one is given
                                       └─ return the folder
    ├─► workspace.attached {name, created, prior_sessions}

 3. create the sandbox ────────────────────────────────────────────►  files/ mounted
                                                                       at /workspace
 4. run the manifest's setup commands  ───────────────────────────►  (every session)
    ├─► sandbox.ready

 5. start the harness ─────────────────────────────────────────────►  the agent reads
    ├─► session.started, harness.started                               and writes
                                                                       /workspace
        ... the agent works. Every change is in files/ on the
            control plane's disk the moment it is made ...

 6. the harness exits, or the budget
    or the clock stops it
    ├─► harness.exited

 7. remove the sandbox ────────────────────────────────────────────►  gone
    ├─► sandbox.removed

 8. record the outcome
    ├─► session.ended {outcome}

 9. hand writer-1 back ─────────────►  update meta.json
                                       (session count, last session, time)
                                       unlock
    ├─► workspace.released
```

Two orderings matter:

- **The workspace is locked before the sandbox exists** (step 2 before 3). A refused session
  never creates a sandbox and never calls a model.
- **The workspace is unlocked after the sandbox is gone** (step 9 after 7). Nothing can still
  be writing to it when the next session takes it.

**Step 2a, when the workspace is busy.** The session ends at once with
`session.ended {outcome: error}`, `aw run` exits 1, and the message names the holder:
`workspace is in use: "writer-1" is held by session D831V`.

## 4. Three sessions, as they happened

Two manifests that differ only in the workspace they name.

**Session 1** names `writer-1`. Prompt: write a note with a codename in it.

```text
workspace.attached {"name": "writer-1", "created": true,  "prior_sessions": 0}

$AW_HOME/workspaces/writer-1/
    files/memory/notes.md      "The launch codename is BLUEHERON."
    meta.json                  sessions: 1
```

**Session 2** names `writer-1` again. A new sandbox, a new session id. Prompt: read the note
and reply with the codename. The agent answered `BLUEHERON`.

```text
workspace.attached {"name": "writer-1", "created": false, "prior_sessions": 1}

$AW_HOME/workspaces/writer-1/
    files/memory/notes.md      unchanged, read by the agent
    meta.json                  sessions: 2
```

**Session 3** names `analyst-1`. Prompt: list `/workspace`. The agent answered `EMPTY`.

```text
workspace.attached {"name": "analyst-1", "created": true, "prior_sessions": 0}

$AW_HOME/workspaces/
    writer-1/files/memory/notes.md     not visible to this session
    analyst-1/files/                   empty
```

## 5. When a session does not end normally

In every case the files stay exactly as the agent left them at that moment. Nothing is
rolled back.

| What happens | The workspace | The session record |
|---|---|---|
| The harness exits non-zero | Released as normal | `outcome: harness_failed` |
| The budget stops the session | Released as normal | `outcome: budget_exhausted` |
| The session expires | The sandbox is destroyed, then the workspace is released | `outcome: expired` |
| The owner presses Ctrl-C | Released as normal | `outcome: interrupted` |
| The workspace is busy | Untouched. The holder carries on | `outcome: error`, no sandbox was created |
| First-use clone fails | Nothing is created. The name can be used again | `outcome: error` |
| `aw` itself is killed (`kill -9`, power loss) | The lock is dropped by the operating system, so the workspace shows `free`. `meta.json` is not updated | Stays at `running` with no `session.ended` |
| `--keep` is used | Released, but the kept sandbox still has it mounted | Normal |

Two of these need care.

**`aw` is killed.** Nothing cleans up, so the sandbox container (`aw-<ID>`) is left running
with the workspace still mounted. The workspace shows `free`, and a new session could take
it while the leftover container can still write to it. Remove the leftover container first:

```sh
docker ps --filter label=agent-workspace.session     # find it
docker rm -f aw-<ID>
```

**`--keep`.** The sandbox is kept on purpose for debugging and still has the workspace
mounted. `aw` prints a warning. Remove the kept sandbox before another session uses that
workspace.

## 6. What is on disk

```text
$AW_HOME/                                  default ~/.agent-workspace
├── aw.db                                  the ledger: one shared database for all sessions
├── sessions/
│   └── <ID>/
│       ├── prompt.txt, harness.out, harness.err      headless sessions only
│       └── workspace/                     only for a session with no named workspace
└── workspaces/
    └── writer-1/
        ├── files/                         the workspace. This, and only this, is mounted
        ├── meta.json                      created when and from what, sessions, last use
        └── lock                           held while a session uses it; holds that session's id
```

`meta.json` and `lock` sit beside `files/`, outside what is mounted. The agent cannot see or
change them.

## 7. The rules that keep workspaces apart

| Rule | Enforced by |
|---|---|
| A name is never a path: no `/`, no `..`, lowercase letters, digits, `.`, `_`, `-` | The manifest parser, and again by the store |
| A sandbox gets one workspace, the one its manifest names | Session control. Only `files/` of that name is mounted |
| Nothing inside a sandbox can ask for another workspace | There is no such request to make. The name comes from the manifest |
| An application's workspaces are its own, also when another has one with the same name ([RFC 0036](rfcs/0036-several-applications.md)) | The store keeps them in a folder for each application, `workspaces/.apps/<application>/` |
| One session per workspace at a time | The lock, taken before the sandbox exists |
| The workspace is handed back only when nothing can write to it | Release happens after the sandbox is removed |

A persistent workspace keeps everything a past session wrote, including anything an agent
was tricked into writing. The next session inherits it.

## 8. Looking at it yourself

```sh
aw workspaces                                   # name, free or in use, sessions, last use
ls   ~/.agent-workspace/workspaces/writer-1/files
cat  ~/.agent-workspace/workspaces/writer-1/meta.json
aw events <ID> | grep workspace                 # attached and released, for one session
```

## 9. Where the files live: now, and in other deployments

**What is used now.** The control plane and the sandbox are on the same machine, so the
workspace is an ordinary folder on that machine's disk, and Docker mounts it straight into
the container (a bind mount). Nothing is copied. A change the agent makes is on the host's
disk at once, and stays there when the container is removed.

That only works while both sides share a disk. When the sandbox runs on another machine, in
a cloud sandbox service, or in a serverless runtime with only a temporary disk, the same
folder has to be delivered another way. These are the usual patterns. **None of them is
built.**

| Pattern | How it works | Good for | Cost |
|---|---|---|---|
| Copy in, copy out | Files are uploaded into the sandbox at the start and downloaded at the end, usually as an archive kept in object storage | Works with any sandbox, including serverless | Slow for big workspaces. Work is lost if the sandbox dies before the copy out |
| Attached volume | A network disk is attached to the sandbox for the session | Large workspaces, long sessions | Tied to one zone or cluster. One attachment at a time |
| Network filesystem | The sandbox mounts a shared filesystem | Several machines reading the same files | Slower file operations, more to operate |
| Snapshot and restore | The provider saves the sandbox's whole disk at the end and restores it next time | Fast resume, nothing to copy | Only where the provider offers it, in the provider's format |
| Git as the store | The workspace is a repository: clone at the start, push at the end | Code, and anything worth a history | Only what is committed survives |

Today's local folder is closest to an attached volume: a disk the sandbox uses directly, with
no copying. It is simpler than all five because there is no second machine.

**Why the rest of the system does not care.** Everything goes through the two operations of
the workspace store ([RFC 0009](rfcs/0009-persistent-workspaces.md)). Only what they do
changes:

| Pattern | `Acquire` does | `Release` does |
|---|---|---|
| Local folder (now) | lock the folder | unlock |
| Copy in, copy out | take a lease, download the archive, unpack it | pack and upload, give up the lease |
| Attached volume | take a lease, attach the volume | detach, give up the lease |
| Snapshot and restore | take a lease, restore the snapshot | take a new snapshot, give up the lease |
| Git as the store | take a lease, clone or pull | commit and push, give up the lease |

The states in section 2 and the steps in section 3 stay the same. With a remote store two
things get harder: step 9 can fail after the session's work is done (an upload fails), and
"one session at a time" needs a lease that several machines agree on, where today one
machine's file lock is enough.

## 10. Not built yet

- Removing a workspace from the command line. Delete its folder while it is `free`.
- A size limit.
- Detecting a leftover sandbox that still mounts a workspace (section 5).
- Workspaces scoped per owner, and a store for deployments where the control plane and the
  sandbox do not share a disk. See RFC 0009.
