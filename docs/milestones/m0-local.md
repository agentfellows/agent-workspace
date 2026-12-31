# M0: Local, single machine

- **Status:** ✅ Done (closed 2026-10-04)
- **Goal:** Prove the core loop on one laptop. An owner runs a manifest, the harness works
  inside a sandbox through the gateway, the budget and clock are enforced, and everything
  lands in the ledger and shows in a live TUI.

## Scope

In: manifest parsing, JSONL ledger, Anthropic gateway with budgets, Docker and `none`
sandboxes, in-process lifecycle, `watch` TUI, CLI.

Out (later milestones): remote participants, network egress enforcement, model/MCP policy,
non-Anthropic providers, replay/summary, browser UI.

## Exit criteria

- [x] `aw manifest validate` catches schema errors, all at once
- [x] A harness in a sandbox reaches the model **only** via the gateway using a session token;
      the owner's key never enters the sandbox (end-to-end test with a fake harness)
- [x] Token and cost budgets stop further model requests; expiry stops requests and destroys the sandbox
- [x] Every lifecycle step and every metered response is in the ledger
- [x] `aw watch <id>` shows the timer, token/cost meters and a live event feed
- [x] Policies the sandbox can't enforce are recorded as `policy.unenforced`
- [x] Manual run: real Claude Code in the Docker sandbox against a real provider, with the budget
      tripping mid-session (checklist below). Met with DeepSeek's Anthropic-compatible API;
      the owner accepted that as enough on 2026-10-04 (see the real-provider run below)

## Work items

| Item | Package | Governing doc | Status |
|---|---|---|---|
| Manifest schema, defaults, strict validation | `internal/manifest` | [RFC 0001](../rfcs/0001-session-manifest.md) | ✅ |
| JSONL ledger writer/reader, offset polling | `internal/ledger` | [RFC 0002](../rfcs/0002-event-ledger.md), [ADR 0006](../decisions/0006-jsonl-ledger-for-m0.md) | ✅ |
| Gateway: token swap, SSE/JSON metering, pricing, budgets, expiry | `internal/gateway` | [RFC 0003](../rfcs/0003-model-gateway.md) | ✅ |
| Sandbox interface; Docker CLI and `none` providers | `internal/sandbox` | [ADR 0005](../decisions/0005-docker-cli-sandbox-for-m0.md) | ✅ |
| Lifecycle orchestration (`run`) | `internal/session` | [architecture §3](../architecture.md#3-session-lifecycle) | ✅ |
| State fold from ledger | `internal/replay` | [RFC 0002](../rfcs/0002-event-ledger.md) | ✅ |
| `watch` TUI | `internal/tui` | [ADR 0003](../decisions/0003-charm-bubble-tea-for-the-tui.md), [ADR 0007](../decisions/0007-harness-owns-the-terminal-in-m0.md) | ✅ |
| CLI: `run`, `watch`, `sessions`, `events`, `manifest validate` | `cmd/aw` | — | ✅ |
| Sandbox image with Claude Code | `images/claude-code` | [ADR 0005](../decisions/0005-docker-cli-sandbox-for-m0.md) | ✅ (built and run 2026-10-04) |
| Dry run: real Claude Code in Docker against a fake upstream | — | [below](#dry-run-2026-10-04) | ✅ |
| Run against a real provider (DeepSeek's Anthropic-compatible API) | — | [below](#real-provider-run-2026-10-04) | ✅ |
| Manual end-to-end run with real Claude Code against the real API | — | — | ⬜ |

## Manual verification checklist

```sh
make build image
export AW_UPSTREAM_API_KEY=sk-ant-...        # owner's key

# 1. No Docker: gateway + ledger + TUI
./bin/aw run -f examples/manifests/hello.yaml --sandbox=none
./bin/aw watch <ID>                         # second terminal

# 2. Docker sandbox
./bin/aw run -f examples/manifests/hello.yaml

# 3. Budget trip: set budget.cost_usd: 0.02 and ask Claude for something long
# 4. Expiry: set duration: 2m and wait
./bin/aw sessions
./bin/aw events <ID> | jq .
```

Things to check: Claude Code's first-run prompt about a custom API key; the rejection message
shown when the budget trips; `sandbox.removed` after exit; no `sk-ant` string in
`docker inspect aw-<ID>` while `--keep` is set.

## Dry run, 2026-10-04

Real Claude Code (2.1.289) in the Docker sandbox on macOS (Docker 29.7.2), through the
gateway, against a local fake of the Messages API passed with `--upstream`. No real API calls
were made, so this checks everything except the real provider. The prompt was piped on stdin
and there was no terminal.

| Check | Result |
|---|---|
| Image builds; `claude`, `git`, `rg` present; runs as `node` | ✅ |
| Harness reaches the model only through the gateway | ✅ The upstream saw the owner's key. The sandbox held only an `aw-sess-…` token |
| Metering | ✅ 1,000 input and 500 output tokens on `claude-opus-5-5` recorded as $0.0140 |
| Budget trip (`cost_usd: 0.03`, a harness that keeps calling) | ✅ Three requests forwarded, the fourth refused, `budget.exhausted` then `gateway.rejected` in the ledger, the upstream saw exactly three |
| Expiry (`duration: 20s`, a 90-second model call) | ✅ `session.expired` at 20s, sandbox destroyed, `aw` exits 1 with "session expired" |
| Owner key absent from `docker inspect` of a live sandbox | ✅ Zero occurrences |
| Sandbox removed after every run | ✅ No containers left |
| Container settings | `cap-drop ALL`, `no-new-privileges`, pids 512, memory 4g, not privileged |
| Egress | ❌ as documented: the sandbox reached `https://example.com`. Recorded as `policy.unenforced` |

Not covered: the real provider, the interactive terminal path (`docker exec -it`, Claude
Code's first-run prompts), `--sandbox=none`, and `aw watch` during a run.

### Findings

1. **Headless already works.** With no terminal and a prompt on stdin, Claude Code runs in
   print mode and exits. What is missing for headless sessions is a way to pass harness
   arguments (for example a structured output format) and to capture the result.
   *Addressed by [RFC 0008](../rfcs/0008-headless-sessions.md).*
2. **The budget refusal reads as an authentication failure.** Claude Code prints
   `Failed to authenticate. API Error: 403 agent-workspace gateway: cost budget exhausted
   ($0.04/$0.03)`. The reason is there, but the prefix is misleading. RFC 0003 chose 403 to
   avoid retries; the error type may need another look.
3. **`aw run` exits 0 after a budget trip**, although the harness exited 1. A caller cannot
   tell a completed session from one stopped by its budget without reading the ledger.
   *Addressed by RFC 0008: outcomes and exit statuses.*
4. **A request in flight at expiry is not metered.** The ledger has its `model.request` and
   no `budget.consumed`, and the session totals show zero requests. Against a real provider,
   tokens generated before the disconnect could be billed and not recorded.
   *Addressed: `session.ended` now waits for metering in flight, so its totals agree with
   the ledger. A reply cut off partway is charged by estimate. A call cut off before any
   usage arrives is charged the provider's count, or a guess when none comes (RFC 0003).*
5. **Budget overshoot is one request.** $0.042 was spent against a $0.03 budget, because the
   check runs before a request and the third request started under the limit. This matches
   RFC 0003.
6. **Requests are large.** Each Claude Code request body was about 80 KB before any
   conversation. Real cost per call will be far above this dry run's fixed usage figures.
7. **The harness picks the model.** Claude Code chose `claude-opus-5-5` on its own. The
   manifest's model setting is not enforced in M0.

## Real-provider run, 2026-10-04

The same setup against a real provider over the internet: DeepSeek's Anthropic-compatible
endpoint, `--upstream https://api.deepseek.com/anthropic`, with a DeepSeek key as
`AW_UPSTREAM_API_KEY`. No code changed. This is not Anthropic's own API. On 2026-10-04 the
owner decided it is enough to close M0: the gateway speaks the same Messages API either way,
and a run against Anthropic's own API adds no new code path. That run is still worth doing
when an Anthropic key is available.

| Run | Result |
|---|---|
| One prompt, one reply | ✅ 1 request, 19,955 input tokens, exit 0 |
| Multi-step task with tool calls | ✅ 6 requests, tools used, a final answer, exit 0. Cache reads were reported by the provider and metered |
| Budget trip (`cost_usd: 0.25`) | ✅ 6 requests forwarded, the 7th refused, `budget.exhausted` then `gateway.rejected`, sandbox removed |
| Owner key in the session folder or output | ✅ None |

Claude Code asked for `claude-opus-5-5`. The provider served `deepseek-v4-pro`. The ledger
shows both: the requested model on `model.request` and the served model on `budget.consumed`.
*By 2026-12-28 DeepSeek's reply repeats the requested name instead. See
[How pricing works](../pricing.md#a-provider-that-repeats-the-name-it-was-asked-for).*

### More findings

8. **Cost is wrong for a provider the price table does not know.** The gateway priced
   `deepseek-v4-pro` at the fallback rate and set `price_unknown`. The multi-step run was
   recorded as $0.355. At the provider's list price it was about $0.04. Token counts were
   right. A dollar budget only means something if prices can be set per upstream.
   *Addressed by [ADR 0011](../decisions/0011-price-table-shared-with-agent-top.md): the
   same run is now recorded at the provider's list price.*
9. **Print mode has its own permissions.** Reads outside `/workspace` were denied by Claude
   Code itself. A headless session needs a way to set the harness's permission mode or
   allowed tools. *Addressed by RFC 0008: `agent.permissions`.*
10. **The agent's own claim about its model is not evidence.** Asked which model it was, it
    answered "Claude Opus 5.5" while DeepSeek served the request. Only the ledger is
    reliable for this.

## Known limitations (accepted for M0)

- Network egress was not restricted in M0. It is now, for the Docker sandbox: see
  [RFC 0006](../rfcs/0006-sandbox-network-policy.md). The dry-run results above predate that.
- Model and MCP allow-lists are recorded, not enforced.
- Only the Anthropic Messages API is metered. OpenAI's API came with [RFC 0038](../rfcs/0038-openai-models-and-codex.md).
- Owner and participant share one machine and one terminal.
- The owner's upstream credential must be an Anthropic **API key**. A Claude subscription
  login (OAuth) can't be used through the gateway yet (RFC 0003 open question).
- Linux + Docker: `aw` run as root makes a workspace the sandbox's user cannot write to. Run it
  as an ordinary user.
- The gateway counts overshoot from in-flight requests (bounded, see RFC 0003). Prices come
  from a table copied from agent-top (ADR 0011); a model in neither the table nor the user's
  file is charged the highest rate in it.
