# RFC 0001: Session manifest

- **Status:** Accepted · partially implemented (M0)
- **Created:** 2026-09-26
- **Component:** `internal/manifest`
- **Related:** [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [RFC 0003](0003-model-gateway.md)

## Summary

A session is fully described by a YAML **manifest**: workspace, allowed harnesses, budget,
and filesystem, network, tool and git policies. The same manifest always produces the same
environment. The manifest is the contract between the owner and every component.

## Motivation

- **Reproducibility:** every participant given the same template must get an identical environment.
- **Reviewability:** the rules a participant worked under are an artifact you can read, diff
  and attach to evidence.
- **Decoupling:** components read the slice of the manifest they enforce and don't call each other.

## Design

### Schema (version 1)

```yaml
version: 1                        # required; only 1 is accepted
name: debug-checkout-service      # required
duration: 75m                     # required; Go duration; clock starts when the harness starts

workspace:
  repository: https://github.com/acme/checkout-service   # git URL or local path; empty = empty dir
  commit: 918af23                 # optional pin; default branch head if empty
  image: agent-workspace/opencode:latest   # default: the image of the first harness
  setup: ["npm ci"]               # run in /workspace before the clock starts

agent:
  harnesses: [opencode]           # required; opencode, claude-code, pi, kodelet, goose, talk, codex, gemini-cli
  model: claude-sonnet-5          # optional pin, told to the harness and enforced (RFC 0011)
  small_model: claude-haiku-4-5   # optional background model; defaults to model
  effort: medium                  # optional: low, medium, high, xhigh or max (RFC 0020)

budget:                           # 0 or omitted = unlimited
  tokens: 250000                  # counted as defined in RFC 0003
  cost_usd: 5.00

filesystem:
  writable: [/workspace]          # default
  denied: [~/.ssh, ~/.aws]

network:
  egress: deny                    # deny (default) | allow
  allow: [registry.npmjs.org]     # only with egress: deny

tools:
  shell: true
  browser: false
  services:                       # the application's own tools (RFC 0013)
    - name: documentation
      url: https://app.example/tools
      token: <secret>             # sent to the service, never to the sandbox
      tools: [search, read_page]  # optional: the only ones the agent may call

inputs:                           # files for this session only (RFC 0018)
  token: <bearer token>           # sent with each fetch, never recorded
  files:                          # at most 10, 20 MB each, 50 MB together
    - name: launch-brief.pdf      # one path segment, in /inputs
      url: https://app.example/v1/runs/42/inputs/0
      bytes: 245760
      sha256: 9f86d0…             # 64 lowercase hex digits
      type: application/pdf

git:
  push: false

observers:
  live: true                      # default true
  record: true                    # default true
```

### Parsing rules

- **Strict:** unknown keys are errors (catches typos like `budgte:`).
- **Complete errors:** validation reports every problem at once, not just the first.
- **The agent is never chosen for the owner** (since 2026-12-29). Until then a file that
  named none got Claude Code. The agents differ in their terms, and Claude Code's limit who
  may be given a session ([RFC 0024](0024-sandbox-images.md)), so the owner names one. Codex
  and Gemini CLI have no image of ours, and need `workspace.image`.
- **Defaults** are applied before validation (`ApplyDefaults`), so every component sees
  explicit values.

### Enforcement map

| Field | Enforced by | M0 |
|---|---|---|
| `duration` | gateway (reject) + control plane (destroy sandbox) | ✅ |
| `workspace.*` | control plane + sandbox | ✅ |
| `agent.harnesses` | control plane (only listed harnesses can be launched) | ✅ |
| `agent.model`, `agent.small_model` | told to the harness, and the gateway refuses other models ([RFC 0011](0011-harness-settings.md)) | ✅ since 2026-10-05 |
| `agent.effort` | the gateway sets it on every request to a model that accepts it ([RFC 0020](0020-effort.md)) | ✅ since 2026-11-16 |
| `budget.*` | gateway | ✅ |
| `filesystem.*` | sandbox mount boundary | ✅ docker for paths outside the workspace, which are never mounted · ❌ a limit inside it: recorded as `filesystem.writable` or `filesystem.denied` · ❌ none |
| `network.*` | sandbox network + egress proxy | ❌ M1 |
| `tools.shell` / `tools.browser` | sandbox image | ❌ M1; `false` is recorded as `policy.unenforced` |
| `tools.services` | the gateway forwards to the application's services, MCP servers ([RFC 0013](0013-tool-services.md), [RFC 0014](0014-mcp-tool-services.md)) | ✅ since 2026-10-05 |
| `tools.services[].tools` | the gateway refuses the service's other tools ([RFC 0013](0013-tool-services.md#naming-the-tools)) | ✅ since 2026-12-30 |
| `git.push` | no git credentials in the sandbox | ✅ by construction |
| `observers.*` | control plane / relay | ❌ relay in M1; `false` is recorded as `policy.unenforced`, as every session is recorded and can be watched |

## Alternatives considered

- **Flags only:** not reviewable, not reproducible across participants.
- **JSON:** fine for machines, worse for people writing challenge configs. The schema is
  JSON-compatible if an API needs it.
- **CUE/Jsonnet:** more power than needed now. Can be layered on to *generate* manifests.

## Security considerations

The manifest is written by the owner and trusted. It's never read from inside the sandbox.
A participant can't alter it: it's loaded once, before the sandbox exists.

## Open questions

- Should the harness list allow per-harness model pins (e.g. Codex → an OpenAI model)?
- How are hidden tests attached? Probably an application-layer extension, not core schema.
- Do we sign manifests so evidence can prove which rules were in force?

## Implementation status

M0: full schema parsing, defaults and validation (`internal/manifest`). Enforcement as in
the table above.
