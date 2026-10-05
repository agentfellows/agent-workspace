# RFC 0008: Headless sessions

- **Status:** Accepted · implemented for the local core
- **Created:** 2026-10-04
- **Component:** `internal/session`, `internal/manifest`, `cmd/aw`
- **Related:** [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0007](../decisions/0007-harness-owns-the-terminal-in-m0.md), [RFC 0001](0001-session-manifest.md), [RFC 0003](0003-model-gateway.md)

## Summary

A session can run with nobody at a terminal. The owner supplies a prompt, the harness works
and exits, its output is kept, and the session reports how it ended. Interactive sessions
(ADR 0007) are unchanged. The manifest gains a section for the harness's own tool
permissions.

## Motivation

Some applications have no participant typing. They hand an agent a job and want the result:
a scheduled task, a batch of jobs, an agent that is one step in a larger system.

The M0 dry runs ([milestone notes](../milestones/m0-local.md)) showed three gaps:

- The harness was always started with no arguments, so there was no way to ask for
  structured output or to set what it may do.
- With no terminal, Claude Code denies anything that would need a yes, including writing
  files. Inside a sandbox that stops it doing its job and protects nothing.
- `aw run` exited 0 after a budget stop. A caller could not tell a finished session from one
  that was cut short without reading the ledger.

## Design

### Starting a headless session

A session is headless when it is given a prompt:

```sh
aw run -f m.yaml --prompt "Summarise the open issues"
aw run -f m.yaml --prompt-file task.md --output-format stream-json
echo "Summarise the open issues" | aw run -f m.yaml
```

Stdin counts as a prompt when it is not a terminal. `--output-format` is `text` (default),
`json` or `stream-json`. The prompt is a property of the run, not of the manifest, so one
manifest can serve many jobs.

The harness receives the prompt on stdin. For Claude Code the command is
`claude --print --output-format <format>`, plus `--verbose` for `stream-json`, which Claude
Code requires. OpenCode and pi were added by [RFC 0012](0012-thin-harnesses.md). Other
harnesses are refused before anything is created.

### Permissions in the manifest

```yaml
agent:
  harnesses: [claude-code]
  permissions:
    mode: full                 # default | full
    allow: ["Read", "Bash(git *)"]
    deny: ["Bash(curl *)"]
```

| Field | Meaning |
|---|---|
| `mode: default` | The harness's own defaults. Headless, that means anything needing approval is denied |
| `mode: full` | The harness never asks. Refused unless the sandbox isolates the filesystem |
| `allow`, `deny` | Tool patterns in the harness's own syntax, passed through |

These are the harness's permissions, applied by the harness, which runs inside the sandbox.
They shape what the agent does. They are not a boundary: per ADR 0004 the boundary is the
sandbox and the gateway. That is why `full` is acceptable inside an isolating sandbox and
refused with `--sandbox=none`.

For Claude Code, `full` becomes `--dangerously-skip-permissions`, and `allow` and `deny`
become `--allowedTools` and `--disallowedTools`. For a harness without a mapping, set
permissions are recorded as `policy.unenforced: agent.permissions`. Permissions apply to
interactive sessions too.

### What a headless session leaves behind

In the session directory, beside the ledger:

| File | Contents |
|---|---|
| `prompt.txt` | The prompt, as given |
| `harness.out` | Everything the harness wrote to stdout. Also passed through to `aw`'s stdout |
| `harness.err` | Everything it wrote to stderr. Also passed through |

The ledger stays the only evidence written by trusted components. It records the prompt's
size and SHA-256, never its text, and names the output file. `harness.out` is content the
agent produced and is to be treated as such.

### Ledger changes

| Event | Change |
|---|---|
| `session.created` | adds `mode`: `interactive` or `headless` |
| `harness.started` | adds `mode`, `argv`, `permissions`, and for headless `prompt_bytes`, `prompt_sha256`, `output` |
| `session.ended` | adds `outcome` and `harness_exit_code`. Errors are `outcome: error` with `error` |

### Outcomes and exit status

| Outcome | Meaning | `aw run` exits |
|---|---|---|
| `completed` | The harness exited 0 | 0 |
| `error` | The session could not be run | 1 |
| `harness_failed` | The harness exited non-zero | 10 |
| `budget_exhausted` | The gateway refused at least one request over budget | 11 |
| `expired` | The duration ran out | 12 |
| `interrupted` | The owner cancelled | 130 |

`budget_exhausted` is decided by the gateway having refused a request, not by the harness's
exit code. A session whose last allowed request used up the budget, and which then finished
normally, is `completed`.

Before the totals are recorded, the gateway is given a few seconds to finish metering
requests still in flight, so `session.ended` agrees with the `budget.consumed` events before
it.

## Alternatives considered

- **A prompt field in the manifest.** It would tie a template to one job.
- **A generic `agent.args` list.** Simple, and it would put harness-specific flags, including
  ones that disable safety checks, in every manifest with no validation. A small typed
  section can be checked and mapped per harness.
- **Always running headless sessions with full permissions.** Right for most sandboxed jobs.
  It would be wrong for `--sandbox=none`, and it would hide the choice from the record.
- **Parsing the harness's output into the ledger.** The ledger would then hold content
  controlled by the agent.

## Security considerations

- `mode: full` with open egress is the combination Claude Code's own help warns about. No
  credentials are in the sandbox, so what is exposed is the workspace. It becomes safe to
  give an agent untrusted input only once egress is enforced (RFC 0006).
- `allow` and `deny` are enforced by the harness, and Claude Code's documentation says its
  command and file rules are not a security boundary.
- `harness.out`, `harness.err` and anything in the workspace are written by the agent. A
  reader of those files must not treat them as trusted.
- `prompt.txt` is stored in clear, with owner-only permissions. Prompts may be sensitive.

## Implementation status

Built in the local core: `--prompt`, `--prompt-file`, stdin prompts, `--output-format`,
`agent.permissions`, the three files, the ledger changes, outcomes and exit statuses, with
unit and end-to-end tests. Checked with real Claude Code in Docker against a real provider
on 2026-10-04: a headless run with `mode: full` wrote a file into the workspace, a budget
stop exited 11, and an expiry exited 12.

Deferred: headless support for other harnesses, a model call still in flight at expiry is
not metered. Returning the result through an API is RFC 0004 slice 1 (`aw serve`).
