# RFC 0023: A session's skills

- **Status:** Accepted · built (2026-11-22)
- **Created:** 2026-11-22
- **Component:** `internal/manifest`, `internal/session`, `internal/sandbox`, `images/goose`
- **Related:** [RFC 0018](0018-session-inputs.md) (a session's inputs, fetched the same way), [RFC 0030](0030-goose-harness.md) (goose)

## Summary

A manifest can name skills, folders in the open skill format each holding a `SKILL.md`, which the agent may load during this session. `aw` fetches them before the sandbox starts, checks each file's size and digest, and mounts them read-only at `/skills`; `$AW_SKILLS` says where. A harness's start script puts them where that harness looks for skills. The agent sees each skill's name and one line, and reads the rest only when its task needs it.

## Motivation

An application that runs many agents wants know-how written once and given to whichever session needs it: how the team writes, how a report is laid out. Putting it in the prompt costs its whole length on every call, whether the task needs it or not. Writing it into a persistent workspace lets the agent change what a later session will follow, so one bad session could rewrite the instructions of every one after it. Harnesses read skills from a folder and load a skill's body only when it applies; a session needs its own, given before it starts and unchangeable.

## Design

```yaml
skills:
  token: <bearer token for the urls below>
  files:
    - path: brand-voice/SKILL.md
      url: https://app.example/v1/runs/42/skills/0
      bytes: 412
      sha256: 9f86d0…
    - path: brand-voice/examples.md
      url: https://app.example/v1/runs/42/skills/1
      bytes: 1290
      sha256: 2c26b4…
```

1. **Validation.** `path` is a skill's name (a-z, 0-9 and single hyphens, at most 64 characters, the open format's rule), then a path inside it of plain names, never `.`, `..` or a hidden file. Every skill named has a `SKILL.md` at its top. At most 100 files and 5 MB together, each at most 1 MB; `url` http or https; `bytes` and `sha256` required. A manifest that breaks one is refused with the rule.
2. **Fetching.** As for inputs (RFC 0018): from the host after the workspace is attached and before the sandbox exists, with `Authorization: Bearer <token>`, each checked against its size and digest. Any refusal ends the session as `error` with `skills.failed` naming the file.
3. **Where they go.** Into `$AW_HOME/sessions/<id>/skills/<path>`, every file 0444 and every folder 0555, then mounted read-only at `/skills` (Docker `:ro`, Apple's containers `readonly`); for `none`, the directory itself, its path in `$AW_SKILLS`. The agent can neither change a skill nor add one.
4. **The harness.** `aw-goose` links `~/.agents/skills` to `/skills`, the folder goose reads for the user's shared skills. It does so only in a container, whose home is the sandbox's own; in `none` it would be the host user's, so there it says that skills are not given. Other harnesses' scripts may do the same for their own folders.
5. **Afterwards.** The directory is removed with the session's other files.
6. **Events.** `skills.fetched` with the skills' names and each file's path, size and digest, never what it says; `skills.failed` with the file and why. The token is never recorded.

Checked on 2026-11-22 in a sandbox image, with the first harness that had this: a skill mounted this way was listed to the model by its name and line, and its body was not sent until asked for.

## Not in this RFC

Skills that change during a session, skills an agent writes, and which skills a session is given: that is the application's choice.
