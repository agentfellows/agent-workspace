# RFC 0011: Harness settings: the model, live output, and quiet traffic

- **Status:** Accepted · implemented for Claude Code
- **Created:** 2026-10-05
- **Component:** `internal/manifest`, `internal/session`, `internal/gateway`, `internal/controlplane`, `sdk/go`
- **Related:** [RFC 0001](0001-session-manifest.md) (`agent.model`), [RFC 0003](0003-model-gateway.md) (its model-policy question), [RFC 0004](0004-platform-api-and-sdks.md) (the service API), [RFC 0008](0008-headless-sessions.md)

## Summary

Three small settings an application needs to run agents for real: tell the harness which
model to ask for, and enforce it at the gateway; follow the harness's output while the
session runs; and stop the harness making calls of its own that the edge then refuses.

## Motivation

Running real Claude Code in Docker through `aw serve`, against an Anthropic-compatible
provider and a local model served by Ollama, showed three gaps:

- **The harness picks its own model.** Claude Code always asked for `claude-opus-5-5`, and
  a small model for background work. A local or low-cost provider serves other names, so
  the session could not run without renaming models on the provider. The record then named
  the wrong model. `agent.model` existed in the manifest but was only recorded as
  `policy.unenforced`.
- **Output only after the end.** `GET /output` returned what the harness had printed so
  far, so an application could not show an agent's work as it happened.
- **Noise in every record.** Claude Code reached for Anthropic directly, outside its model
  calls, one to five times a session. The edge refused every attempt and recorded it.

## Design

### The model

```yaml
agent:
  model: qwen2.5:7b            # what the harness asks for; the gateway allows only this
  small_model: qwen2.5:7b      # optional: its background model, defaulting to model
```

- **Told to the harness.** For Claude Code, `model` becomes `ANTHROPIC_MODEL`, and
  `small_model` (or `model`) becomes `ANTHROPIC_DEFAULT_HAIKU_MODEL`, with the older
  `ANTHROPIC_SMALL_FAST_MODEL` set too.
- **Enforced at the gateway.** With `model` set, a request naming any model other than
  `model` or `small_model` is refused with `403 permission_error` and a `gateway.rejected`
  event, before it reaches the provider. This answers RFC 0003's open question: **reject,
  not rewrite.** A rewritten request would make the record say one thing while the harness
  believed another.
- **Unset means any model**, as before.
- `small_model` without `model` is refused, and model ids may not contain spaces or commas.
- `agent.model` is no longer recorded as `policy.unenforced`.

The enforcement does not depend on the harness: a harness that ignores the setting is
refused, and the refusal is in the record.

### Live output

`GET /v1/sessions/{id}/output?follow=1` streams the harness's output as it is written and
ends once the session will write no more. It carries the same headers as `/output`: plain
text, `nosniff`, and `X-Agent-Workspace-Trust: agent-output`. The Go SDK's
`FollowOutput(ctx, id)` returns it as an `io.ReadCloser`.

With `output_format: stream-json`, each line is one of the harness's own events (its
messages, tool calls and final result), so an application can show the agent at work. It is
still the agent's own account: figures come from the events.

### Quiet traffic

Claude Code is started with `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, which stops its
telemetry and update checks. The edge would refuse them anyway; this keeps the record to
what the agent actually tried to do.

## Alternatives considered

- **Rewriting the model in the gateway.** Lets a manifest work with a harness that cannot
  be told its model, at the cost of an honest record. Rejected for now. It may return as an
  explicit, recorded mapping in an upstream profile ([RFC 0010](0010-upstream-credentials.md)).
- **Model names in the upstream profile only.** The model is a property of the work as much
  as of the provider, and the manifest is where the application states the work.
- **Streaming the output as events in the ledger.** The ledger holds only what trusted
  components write (RFC 0002). Output stays a separate, labelled stream.

## Security considerations

- The model setting reaches the harness as environment variables inside the sandbox. They
  hold no secret. The gateway, outside the sandbox, is what enforces the model.
- The session token is set after the harness settings, so no setting can replace it.
- Followed output is agent-written text, served as such.

## Implementation status

Built on 2026-10-05, with tests: manifest validation, the harness environment, the gateway
refusing other models without calling the provider, a session through the service whose
harness sees its settings, a session refused for asking for another model, and output that
arrives while the session is still running.

Checked with real Claude Code 2.1.289 in Docker against `qwen2.5:7b` on Ollama 0.35,
through `aw serve`: Claude Code started on `qwen2.5:7b`, every request named it and was
served by it, there were no `network.blocked` events (one to five before), and the followed
output arrived as the session ran, from its start at 0.7 seconds to its answer at 41.

For other harnesses the model is enforced at the gateway but not yet told to the harness.

## Evidence: a second harness on a local model

Run on 2026-10-05 to judge whether a lighter harness suits small open models: the same
three tasks, twice each, on `qwen2.5:7b` under Ollama 0.35 (Apple M5 Pro, 48 GB), each run
in its own Docker container, with a proxy in front of Ollama counting requests and tokens
alike for every setup, and a script judging every result.

| | Claude Code 2.1.289 | OpenCode 1.18.34, OpenAI format | OpenCode 1.18.34, Anthropic format |
|---|---|---|---|
| Write and run a script | 2 of 2 | 2 of 2 | 1 of 2 |
| Fix a bug so a test passes | 1 of 2 | 0 of 2 | 1 of 2 |
| Count rows in a CSV | 0 of 2 | 0 of 2 | 0 of 2 |
| **Passed** | **3 of 6** | **2 of 6** | **2 of 6** |
| Median time per run | 42 s | 9 s | 10 s |
| Median input tokens per run | about 34,000 | about 13,700 | about 13,600 |

- OpenCode was four to five times faster and used about 2.5 times fewer tokens. It was not
  more successful: the 7B model was the limit in every setup.
- **OpenCode works through the Anthropic Messages API** as well as through its usual
  OpenAI-compatible setup. So it could run as a second headless harness through the
  existing gateway and metering, without the OpenAI metering adapter RFC 0003 expected.
  Telling it its model would then be a setting in its own configuration file rather than
  environment variables.
