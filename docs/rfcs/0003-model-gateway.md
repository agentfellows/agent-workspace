# RFC 0003: Model gateway

- **Status:** Accepted · partially implemented (M0)
- **Created:** 2026-09-26
- **Component:** `internal/gateway`
- **Related:** [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [RFC 0001](0001-session-manifest.md), [RFC 0002](0002-event-ledger.md)

## Summary

A reverse proxy between the harness and the model provider. It is the only place the owner's
credential exists. It meters every model response, enforces the session's token/cost budget
and expiry, and records usage to the ledger.

## Motivation

"Borrowing the owner's agent capability without the owner's credentials" is the core
primitive. Harnesses already support a configurable base URL (e.g. Claude Code reads
`ANTHROPIC_BASE_URL`), so a proxy delegates capability without modifying the harness.

## Design

### Request path

```text
harness ──(x-api-key: pw-sess-…)──► gateway ──(x-api-key: sk-owner…)──► api.anthropic.com
                                      │
                                      ├─ 1. authenticate session token (constant-time compare)
                                      ├─ 2. reject if expired or budget exhausted  → 403 + gateway.rejected
                                      ├─ 3. POST /v1/messages: parse model & stream → model.request
                                      ├─ 4. swap credential, drop Accept-Encoding, forward
                                      └─ 5. on 200: wrap body in a meter; at EOF    → budget.consumed
```

- The session token is accepted from `x-api-key` or `Authorization: Bearer`. The upstream
  request always carries only the owner's `x-api-key`.
- `/v1/messages/count_tokens` and `/v1/models` are authenticated and forwarded but not metered. Every other path is refused: it would use the owner's key with no budget and any model.
- Rejections use the Messages API error shape, so the harness shows the message to the participant:
  `{"type":"error","error":{"type":"permission_error","message":"agent-workspace gateway: token budget exhausted (…)"}}`.
  We use 403 rather than 429 because 429 tells clients to retry.

### What the provider would do by itself

A model request can ask the provider to act: to search the web, to fetch a page or a picture,
to run code on its machines, to call an MCP server at any address. That traffic does not pass
the session's edge ([RFC 0006](0006-sandbox-network-policy.md)), so an agent with no network could
still send data out in it. Most of it is also charged by the call, which the usage count does
not show. Added on 2026-12-31, after a trial request with an MCP server of its own went
through.

The gateway refuses such a request with 403 and records `gateway.rejected`. It lets through
only what it knows the sandbox does itself, so a new kind of tool is refused until it is added:

| Part of a Messages request | Let through |
|---|---|
| `tools[].type` | none, `custom`, and the types the agent runs: `bash_*`, `text_editor_*`, `computer_*`, `memory_*`; and `tool_search_tool_*`, which looks only through the request's own tools |
| `source.type` of a picture or document | `base64`, `text`, `content`. Not `url`, nor `file`, which is one the owner has stored |
| `mcp_servers`, `container` | not at all |
| `speed` | `standard` only: the others have a price of their own |

A request that two JSON readers could understand differently, such as one with a name given
twice, is refused too. The same holds for `count_tokens`.

One thing people will notice: Claude Code's `WebSearch` is a search by the provider, so it does
not work in a session. A tool service of the application can offer a search instead.

### Metering

The meter passes bytes through unchanged (streaming is preserved with `FlushInterval: -1`) and:

- **SSE** (`text/event-stream`): parses `data:` lines. `message_start.message.usage` gives
  input, cache-write and cache-read tokens and the model. `message_delta.usage` is
  *cumulative*, so later values replace earlier ones.
- **JSON:** buffers up to 16 MiB and reads `usage` at EOF.
- It reports exactly once, at EOF or on `Close`.
- **A reply cut off before its count.** The provider counts a reply's output only near its
  end, so an agent that hung up just before that would have been charged almost nothing.
  The gateway estimates the output it has no count for, at 3 bytes a token, and marks the
  event `usage_estimated`. The estimate errs towards charging more. It covers the text, tool
  arguments and thinking passed on. It does not cover thinking the provider keeps hidden.
- **A call the agent hangs up on before any count.** The provider may still charge for it, so
  the gateway stays on the line without the agent, for up to 2 minutes, until the provider
  says what the call used: in the first event of a stream, or at the end of a reply sent in
  one piece. Then it hangs up too, and charges that count. If the provider refuses the call
  instead, it is `model.failed` and costs nothing. So is an error that comes inside an answer
  with status 200, before any of the answer. After some of it, the call is charged, and its
  `budget.consumed` has the reason in `failed`.
- **When that count never comes,** or the session ends first (the end waits 3 seconds), the
  gateway charges a guess and marks it `usage_estimated`: a token for every 3 bytes sent, at
  the price of a long cache write. For a reply in one piece it adds the longest answer the
  call allowed, since all of it may have been written. A call that never reached the provider
  is not charged.

### What counts against the budget

- **Tokens** = `input_tokens + cache_creation_input_tokens + output_tokens`.
  Cache reads are **excluded**. An agent re-reads its whole context on every turn, so
  counting cache reads would exhaust any sensible token budget within a few turns and the
  number would mostly measure conversation length.
- **Cost** includes everything, using list prices per model (`pricing.go`): input, output,
  cache reads at the model's cache-read rate, cache writes at 1.25× input (5-minute TTL) or
  2× input (1-hour TTL). If the per-TTL split is absent, all writes are treated as 5-minute.
- **Unknown models** are charged at the most expensive known rates and flagged
  `price_unknown`, so they can't slip under a budget.

### Budget semantics

The check happens **before** forwarding. A request in flight when the budget is crossed
completes. Overshoot is therefore bounded by the concurrent requests at the crossing point
(harnesses rarely run more than a few). `budget.exhausted` is emitted once.

## Alternatives considered

- **Harness-level limits** (e.g. a max-turns setting): the participant controls these.
  Rejected under ADR 0004.
- **Provider-side spend limits / per-session API keys:** too coarse (per workspace), slow to
  provision, and no per-session evidence. May complement the gateway later as a backstop.
- **Pre-estimating cost with `count_tokens` and rejecting mid-request:** extra latency on
  every call to avoid a small overshoot. Not worth it yet.

- **Charging a guess for every call hung up on:** simpler, but unfair. In a long session most
  of what a call sends is in the provider's cache, which costs little and does not count
  against the token budget. A person who stops the agent just before it answers would be
  charged for the whole conversation again.

## Security considerations

- The owner's key never enters the sandbox environment. The `none` sandbox also strips
  `ANTHROPIC_*`, `CLAUDE_CODE_*` and `AW_*` from the harness environment. This is
  tested end to end with a fake harness.
- The session token is visible inside the sandbox by design. It is only valid at this
  gateway, for this session, until expiry.
- M0 listens on `127.0.0.1` with plain HTTP. When the gateway leaves the host (M1), it needs TLS.

## Open questions

- **Model policy:** decided in [RFC 0011](0011-harness-settings.md): reject, not rewrite,
  with `agent.model` and `agent.small_model` as the allow-list.
- **Other providers:** Codex speaks the OpenAI API. It needs a second metering adapter behind
  the same budget accounting.
- **Owner auth:** support OAuth tokens as the upstream credential in addition to API keys.
  *Taken up by [RFC 0010](0010-upstream-credentials.md). A subscription token cannot be held
  by the gateway under Anthropic's terms, so that RFC handles subscriptions differently.*
- **Content capture for replay (M2):** recording prompts and responses raises retention and
  privacy questions.

## Implementation status

M0: Anthropic Messages API, token swap, SSE and JSON metering, token/cost budgets, expiry,
ledger events, and tests with a fake upstream (`gateway_test.go`) plus an end-to-end session
test. Prices come from a table copied from agent-top
([ADR 0011](../decisions/0011-price-table-shared-with-agent-top.md)); verify before relying
on it for billing.
