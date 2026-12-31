# RFC 0009: Persistent workspaces

- **Status:** Accepted · implemented for the local core
- **Created:** 2026-10-04
- **Component:** `internal/workspace`, `internal/session`, `internal/manifest`, `cmd/aw`
- **Related:** [ADR 0010](../decisions/0010-sandbox-interface-free-of-docker-assumptions.md), [RFC 0001](0001-session-manifest.md), [RFC 0008](0008-headless-sessions.md)

## Summary

A manifest can name its workspace. Sessions that name the same workspace see the same
files, one session at a time. A session that names none gets a fresh workspace of its own,
as before.

## Motivation

Until now every session started from an empty folder or a fresh clone and its files went
with it. That suits a one-off job. It does not suit work that continues: an agent that keeps
notes and picks up where it left off, a participant who returns to an exercise, a long task
split across several budgeted sessions.

## Design

### In the manifest

```yaml
workspace:
  name: writer-1                 # persistent; leave out for a per-session workspace
  repository: https://github.com/acme/site   # used only when writer-1 is first created
  setup: ["npm ci"]              # still runs at the start of every session
```

A name is 1 to 63 characters of `a-z`, `0-9`, `.`, `_` and `-`, starting with a letter or
digit and without `..`. A name is never a path.

### Lifecycle

1. **First use.** The workspace is created. If the manifest gives a repository it is cloned
   into it. A creation that fails leaves nothing behind.
2. **Every use.** The session takes exclusive hold of the workspace, mounts it at
   `/workspace`, and hands it back after the sandbox has been removed.
3. **Later uses.** The files are as the last session left them. `repository` and `commit`
   are not applied again.

A second session that names a workspace already in use is refused before its sandbox is
created, with the holding session's id in the error.

[Workspace lifecycle](../workspace-lifecycle.md) walks through this step by step, with the
state on disk and the ledger events at each point, and what happens when a session fails.

### The store

All access goes through one interface:

```go
type Store interface {
    Acquire(ctx context.Context, req Request) (Lease, error)
    List() ([]Info, error)
    Delete(app, name string, away func(sessionID string) bool) error
}

type Lease interface {
    Dir() string      // a local directory, valid until Release
    Created() bool
    Info() Info
    Release() error
}
```

"Give me this workspace for a session" and "take it back". The local store keeps each
workspace as a directory:

```text
$AW_HOME/workspaces/<name>/
    files/       the workspace, mounted at /workspace
    meta.json    when it was created, from what, and by which sessions it was used
    lock         held by the session using it
```

The lock is an advisory file lock. The kernel drops it if the process dies, so a crashed
session never leaves a workspace stuck.

### Deleting, and the size

`DELETE /v1/workspaces/{name}` deletes a workspace and its files for good. One that a
session holds is refused with `conflict`, an idle warm session (RFC 0032) included: the
application ends that session first, so no session loses its files without being told. An
application can delete its own only; the owner names an application with `?app=`.

The folder is moved out of the way before its files are removed, so the name is free at
once and a session never gets half of the old files.

`GET /v1/workspaces` says what each takes on disk, `size_bytes`, as it was when a session
last gave the workspace back. There is no limit in `aw`: the application decides what is
too much, and deletes it.

On a fleet, both reach the workers that are connected. A workspace on one that is not is
neither listed nor deleted.

### Ledger

| Event | Payload |
|---|---|
| `session.created` | adds `workspace`, the name, when one is used |
| `workspace.attached` | `name`, `created`, `prior_sessions` |
| `workspace.released` | `name`. Always after `sandbox.removed` |

`aw workspaces` lists them with their state, session count and last use.

### No sharing between workspaces

A workspace's files reach a sandbox in exactly one way: the control plane mounts that one
workspace, and only it, for the session that named it.

- A name cannot contain a path separator or `..`, so no name resolves outside the store or
  into another workspace.
- A sandbox is given one workspace. Nothing inside the sandbox can ask for another.
- Two sessions never hold the same workspace at once.
- The agent chooses nothing here. The name comes from the manifest, which the owner or the
  application writes.

Sharing, when wanted, has to be a deliberate act by the application: a file copied in, or a
future read-only mount. It never happens by default.

### Other deployments

The local store assumes the control plane and the sandbox share a filesystem, which is true
for Docker on one machine. Per ADR 0010 nothing outside the store relies on that. A store
for a deployment without a shared filesystem keeps the same two operations and changes what
they do:

| Operation | Local store | A remote store |
|---|---|---|
| `Acquire` | lock the directory | take a lease, then fetch the files or attach a volume |
| `Release` | unlock | save the files or detach, then give up the lease |

There, isolation between owners comes from the store being scoped to one owner: its own
storage prefix or volume, and credentials that can read nothing else. That is the same rule
as above, enforced by storage permissions instead of by directory layout.

## Alternatives considered

- **Keep the workspace inside the first session's directory and point later sessions at
  it.** Ties a long-lived thing to one session's record and makes cleanup of either unsafe.
- **Let several sessions share a workspace at once.** Two agents editing the same files
  without coordination is the failure this is meant to avoid. Coordination belongs to the
  application.
- **Snapshot the whole sandbox instead of keeping files.** Faster to resume, but only where
  a provider supports it and in a provider's own format. It can be added as an optimisation
  behind the same store.

## Security considerations

- A persistent workspace carries whatever a past session left in it, including anything an
  agent was tricked into writing. A later session inherits it. Applications that feed agents
  untrusted input should treat workspace contents accordingly.
- Workspace names come from manifests. Validation is done both when the manifest is parsed
  and again by the store, so a caller that builds a request by hand cannot skip it.
- `meta.json` and `lock` sit beside `files/`, outside what is mounted, so the agent cannot
  alter them.
- Files are stored in clear on the control plane's disk. Their protection is that of
  `$AW_HOME`.

## Implementation status

Built in the local core: `workspace.name`, the local store, locking, the ledger events and
`aw workspaces`, with unit and end-to-end tests. Checked with real Claude Code in Docker on
2026-10-04: a second session read a note the first had written, a session naming a different
workspace saw an empty directory, and a session naming a workspace in use was refused.

Added on 2026-12-31: deleting a workspace through the API, and its size in the list.

Deferred: deleting a workspace from the CLI, a size limit, a remote store, read-only
mounts of a second workspace, and per-owner scoping (with tenants, RFC 0004).
