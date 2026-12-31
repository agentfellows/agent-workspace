# How pricing works

Status: living document · Last updated: 2026-12-28
Related: [ADR 0011](decisions/0011-price-table-shared-with-agent-top.md) (the price table), [RFC 0003](rfcs/0003-model-gateway.md) (the gateway), [How a headless session works](headless-sessions.md)

A picture-first explanation of how the gateway turns a model's reply into dollars, and how
those dollars stop a session. The figures below are from real sessions against DeepSeek on
2026-10-04, when its replies still named its own model. Section 4 says what changed.

## 1. The picture

```text
                                   GATEWAY (inside aw)
   sandbox                ┌──────────────────────────────────────────────┐
   ───────                │                                              │
   model call ──────────► │ ① budget left?  clock left?                  │
                          │      no  ──► 403 "cost budget exhausted"     │
                          │      yes ──► forward to the provider ──────────────► PROVIDER
                          │                                              │
                          │ ② the reply streams back through the meter ◄────────  reply
   ◄───────────── reply   │      it reads: the model that answered       │        + usage
                          │                the token counts              │
                          │                                              │
                          │ ③ look up that model in the price table      │
                          │      ┌──────────────────────────────────┐    │
                          │      │ built-in table (from agent-top)  │    │
                          │      │ + your prices.toml over it       │    │
                          │      └──────────────────────────────────┘    │
                          │                                              │
                          │ ④ tokens × rates = dollars                   │
                          │ ⑤ add to the session's totals ─────────────────────► ledger:
                          │      the next call is checked at ①           │      budget.consumed
                          └──────────────────────────────────────────────┘
```

Three things to take from it:

- **The price is for the model that the reply names,** not the one the agent asked for. Some
  providers repeat the asked name, and then you name their models
  ([section 4](#a-provider-that-repeats-the-name-it-was-asked-for)).
- **Counting happens after a reply, checking happens before the next request.** That is
  why a session can end slightly over its budget.
- **The table is data, not code.** A new model or a corrected price needs no new release.

## 2. One request, priced by hand

From a real session. Claude Code asked for `claude-opus-5-5`, DeepSeek served
`deepseek-v4-pro`, and the reply reported this usage:

```text
input_tokens                  111
cache_read_input_tokens    19,968      ← the long system prompt, already cached
cache_creation_input_tokens     0
output_tokens                   2
```

The table's row for `deepseek-v4-pro`, in US dollars per million tokens:

| Input | Output | Cache read | Cache write |
|---|---|---|---|
| 1.32 | 3.96 | 0.044 | 1.32 |

```text
input        111 × 1.32  / 1,000,000  = $0.000147
cache read 19,968 × 0.044 / 1,000,000  = $0.000879
output         2 × 3.96  / 1,000,000  = $0.000008
                                         ─────────
                                         $0.001033   ← the ledger says 0.001033032
```

The ledger line:

```text
gateway  budget.consumed  {"model": "deepseek-v4-pro",
                           "usage": {"input_tokens": 111, "cache_read_input_tokens": 19968,
                                     "output_tokens": 2, ...},
                           "tokens": 113, "cost_usd": 0.001033032,
                           "totals": {"requests": 2, "tokens": 20179, "cost_usd": 0.027691752}}
```

Cache reads are about thirty times cheaper than fresh input here. Most of a session's
tokens are the same system prompt sent again, so caching is most of the saving.

## 3. How a model name finds its row

```text
 model in the reply               after cleaning              row used
 ──────────────────               ──────────────              ────────
 claude-sonnet-4-6-20251114   ──► claude-sonnet-4-6-20251114  claude-sonnet-4-6
 us.anthropic.claude-opus-5-5 ──► claude-opus-5-5             claude-opus-5-5
 DeepSeek-V4-Pro              ──► deepseek-v4-pro             deepseek-v4-pro
 claude-fable-5-1             ──► claude-fable-5-1            claude-fable-5-1  (not claude-fable-5)
 my-local-model               ──► my-local-model              none: charged the highest rates
```

The rules:

1. Lowercase the name.
2. Drop a leading `anthropic.` or `us.anthropic.`, so cloud model ids find the same row.
3. Of all the rows whose prefix matches the start of the name, the longest wins. A dated
   id finds its base model, and `claude-fable-5-1` is not priced as `claude-fable-5`.
4. If a row gives no cache-write prices, they are 1.25 times (5-minute cache) and 2 times
   (1-hour cache) the input price, as Anthropic charges.

## 4. A model the table does not know

agent-top, where the table comes from, leaves an unknown model unpriced. The gateway cannot:
a budget that an unknown model slips under is no budget. So an unknown model is charged the
**highest rate of each kind in the whole table**, and every one of its `budget.consumed`
lines carries `"price_unknown": true`.

On 2026-10-04 the highest rates were $30 per million input tokens and $180 per million
output tokens. A session on an unlisted local model will hit its budget early, on purpose,
until you add a row for it.

This is what it looked like before DeepSeek was in the table. Two nearly identical one-reply
sessions, ten minutes apart, with prices hard-coded in the first and taken from the table in
the second:

| | Before the table | After the table |
|---|---|---|
| Tokens | 19,956 | 20,179 |
| Recorded cost | $0.1997, `price_unknown` | $0.0277 |
| Rates used | the fallback | DeepSeek's list price |

The token counts were right both times. Only the price was wrong, by about seven times.

### A provider that repeats the name it was asked for

Claude Code asks for Claude models by name, whichever provider your key is for. DeepSeek
answers `claude-opus…` with `deepseek-v4-pro`, and bills that price. On 2026-10-04 its reply
said `deepseek-v4-pro`. On 2026-12-28 it said `claude-opus-5-6`, the name it was asked for, so
the gateway charged Claude's price. One session was recorded as $0.098. At DeepSeek's list
price it was $0.022 at peak hours, and half that at the hour it ran.

There are two ways to put it right:

- **In the session file,** name the provider's own model: `agent.model: deepseek-v4-pro`. The
  agent then asks for it by that name. This works everywhere, `aw run` included.
- **In the provider's profile,** say once which model stands for which. This covers every
  session that names no model, or a Claude one:

```toml
# ~/.agent-workspace/upstreams.toml
default = "deepseek"

[upstream.deepseek]
kind = "compatible"
base_url = "https://api.deepseek.com/anthropic"
key_env = "DEEPSEEK_API_KEY"
models = { "claude-opus" = "deepseek-v4-pro", "claude" = "deepseek-flash" }
```

- **The left side is how the asked name starts,** in lower case. The longest one that matches
  wins, so `claude` covers every other Claude model.
- **The gateway asks for the name on the right.** The reply then has that name, and the price
  is right.
- **The record keeps both.** `model.request` has the asked name in `model`, and the other in
  `sent_as`. In a fleet the server changes the name, so there `sent_as` is not recorded.
- **Your manifest does not change.** Its list of allowed models has the names the agent asks for.

The model pairs above are from [DeepSeek's guide](https://api-docs.deepseek.com/guides/anthropic_api),
read on 2026-12-28.

`aw serve` and `aw fleet start` read this file. `aw run` does not, and `models` does not apply
to the provider given with `--upstream`. For those, use the session file.

## 5. Where the table comes from

```text
 agent-top repository                      agent-workspace repository
 ────────────────────                      ──────────────────────────
 crates/agent-top-core/prices.toml ─────►  internal/gateway/prices.toml
   the source; edited here only    make prices   a verbatim copy, compiled into aw
                                                 a test fails if the two differ
                                                          │
                                                          ▼
 $AW_PRICES  or  $AW_HOME/prices.toml  ──────────►  merged over it when aw starts
   your own rows: same prefix replaces,             an invalid file is an error,
   a new prefix is added                            not a warning
```

The built-in rows carry the date they were checked against each vendor's price page.
Anthropic's were checked on 2026-10-01.

To price a local model, or correct a price, add a row to your own file:

```toml
# ~/.agent-workspace/prices.toml   (dollars per million tokens)
[[model]]
prefix = "my-local-model"
input = 0
output = 0
```

Then `aw prices` shows the table in effect and where each row came from:

```text
MODEL PREFIX     INPUT  OUTPUT  CACHE READ  WRITE 5M  WRITE 1H  FROM
claude-opus-5-5  4      20      0.2         5         8         builtin
deepseek-v4-pro  1.32   3.96    0.044       1.32      1.32      builtin
my-local-model   0      0       0           0         0         user
```

`aw prices <model>` shows the price one model id would get, after cleaning:

```text
$ aw prices us.anthropic.claude-opus-5-5
us.anthropic.claude-opus-5-5  4   20   0.2  5   8   table

$ aw prices some-unlisted-model
some-unlisted-model           30  180  30   30  30  unknown model: charged the highest rate in the table
```

OpenAI charges more for a long prompt. Above 272,000 tokens the whole request costs twice the
input prices and 1.5 times the output price. The gateway knows this rule, and the table has the
ordinary price.

If a third project needs the same table, the plan is for it to move out of agent-top into a
small shared dataset of its own, and for this copy to follow it.

## 6. From dollars to a stopped session

```text
 cost_usd: 0.25

 request 1  ──► $0.208 ─┐
 request 2  ──► $0.218  │  each checked before it is sent:
   …                    │  total still under $0.25, so it goes
 request 6  ──► $0.260 ─┘  ← started at $0.247, finished over
 request 7  ✗  refused: "cost budget exhausted ($0.26/$0.25)"
            session ends: budget_exhausted, exit code 11
```

A token budget (`budget.tokens`) works the same way with token counts, and needs no prices
at all. Both can be set. Whichever runs out first stops the session.

## 7. What pricing does not do

- **It is list price, not your bill.** Discounts, batch rates, credits and taxes are not
  known to the gateway. Check before using these figures for billing.
- **One price per model.** DeepSeek charges half price off-peak. The table carries the peak
  price, so off-peak use is over-counted, never under.
- **An unknown model is over-charged** until you add a row. That is deliberate.
- **A call cut off is sometimes an estimate.** When the agent hangs up before the reply
  starts, the gateway waits for the provider's own count and charges that. When the count
  never comes, or a reply is cut off partway, it charges an estimate that errs on the high
  side, and marks it `usage_estimated` ([RFC 0003](rfcs/0003-model-gateway.md)).
- **A subscription has no per-token price.** Only API keys are supported as the upstream
  credential today.
- **Only two formats are metered:** Anthropic's Messages API and OpenAI's Responses API. Harnesses
  that speak another cannot be priced yet.

## 8. See it yourself

```sh
aw prices                                   # the table in effect, and where each row came from
aw prices <model-id>                        # the price one model id would get
aw events <ID> | grep budget.consumed       # what each reply cost, and the running total
aw events <ID> | grep price_unknown         # any reply priced at the fallback rates
```

## OpenAI's models

An upstream of kind `openai` sends a session's calls to OpenAI, with your OpenAI API key. Two
agents can use it: Codex, which speaks nothing else, and OpenCode:

```toml
# ~/.agent-workspace/upstreams.toml
[upstream.openai]
kind = "openai"
key_env = "OPENAI_API_KEY"
```

```yaml
# in the session file
agent:
  harnesses: [codex]      # or opencode
  model: gpt-5.6-sol
```

With `aw run`, which does not read `upstreams.toml`, set `AW_UPSTREAM_API_KEY` to the OpenAI key and
add `--upstream https://api.openai.com`.

- **OpenAI does nothing by itself.** Web search, file search, OpenAI's own containers and MCP
  servers that OpenAI calls are refused, since they would pass your network rules and budget by.
- **Nothing is kept in your OpenAI account,** and every call has the ordinary speed and price.
- **Only an API key works,** not a ChatGPT subscription.
