# RFC 0018: A session's inputs

- **Status:** Accepted · built (2026-11-08, limits as recommended)
- **Created:** 2026-11-07
- **Component:** `internal/manifest`, `internal/session`, `internal/sandbox`
- **Related:** [RFC 0009](0009-persistent-workspaces.md) (the workspace), [RFC 0013](0013-tool-services.md) (a service's token in the manifest), [RFC 0016](0016-apple-container-sandbox.md) (Apple's containers)

## Summary

A manifest can name files the agent is given for this session only: each fetched by `aw` before the sandbox starts, checked against its size and digest, and mounted read-only at `/inputs`. The workspace is unchanged, so a persistent workspace never fills with one task's files, and the agent cannot change what it was given.

## Motivation

An application asking an agent to work on a document has no way to hand it over. Writing it into a persistent workspace mixes one task's files with every other session's and lets the agent change the original; putting its text in the prompt loses the file. A session needs its own files, given before it starts and gone when it ends.

## Design

```yaml
inputs:
  token: <bearer token for the urls below>
  files:
    - name: launch-brief.pdf
      url: https://app.example/v1/runs/42/inputs/0
      bytes: 245760
      sha256: 9f86d0…
      type: application/pdf
```

1. **Validation.** At most 10 files and 50 MB together, each at most 20 MB; `name` a single path segment, unique; `url` http or https; `bytes` and `sha256` required. A manifest that breaks one is refused with the rule, before anything starts.
2. **Fetching.** After the workspace is attached and before the sandbox starts, `aw` fetches each file with `Authorization: Bearer <token>`, from the host, not the sandbox, so the sandbox's network policy is unchanged. A body longer than `bytes` is cut off and refused; one whose digest differs is refused. Any refusal ends the session as `error` with `inputs.failed` naming the file; the agent never starts.
3. **Where they go.** Into `$AW_HOME/sessions/<id>/inputs/`, mode 0444, then mounted read-only at `/inputs`: a bind mount with `readonly` for Docker, `--mount type=bind,…,readonly` for Apple's containers, and for `none` the directory itself, read-only, its path in `$AW_INPUTS`. `$AW_INPUTS` is set to `/inputs` in the other sandboxes too.
4. **Afterwards.** The directory is removed with the session's other files when the sandbox is removed.
5. **Events.** `inputs.fetched` with each file's name, size and digest, never its contents; `inputs.failed` with the file and why. The token is never recorded, as a tool service's is not.

## Not in this RFC

Inputs that change during a session, inputs written back out, and fetching from inside the sandbox.

## Decided

1. The limits: 10 files, 20 MB each, 50 MB together, so a session never starts slowly by surprise.

## Implementation

Built on 2026-11-08: `manifest.Inputs` and its validation, `internal/session/inputs.go` (fetching, checking, `inputs.fetched` and `inputs.failed`), and `sandbox.Spec.InputsDir`, mounted with `-v <dir>:/inputs:ro` for Docker and `--mount type=bind,source=<dir>,target=/inputs,readonly` for Apple's containers. A service answers a session's creation before its inputs are fetched, as it does before the sandbox starts; a file that cannot be fetched shows as `inputs.failed` and the session ending as `error`.
