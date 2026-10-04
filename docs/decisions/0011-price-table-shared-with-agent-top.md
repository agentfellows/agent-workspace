# ADR 0011: The price table is a copy of agent-top's

- **Status:** Accepted
- **Date:** 2026-10-04

## Context

The gateway needs prices to turn token usage into dollars and to enforce a cost budget
([RFC 0003](../rfcs/0003-model-gateway.md)). M0 had ten Anthropic models written into Go
code. The first run against another provider showed the cost of that: a model the code did
not know was charged the fallback rate, and a session that cost about $0.04 at list price
was recorded as $0.355.

The owner's other project, agent-top, already maintains a price table as data:
`crates/agent-top-core/prices.toml`, with rows for Anthropic, Google, OpenAI and DeepSeek
models, a date each group was checked, and a user file merged over it. agent-top is a Rust
binary, so its code cannot be called from here, and running it as a subprocess for a table
lookup would add a runtime dependency for no gain. The data file and its rules can be shared.

## Decision

- `internal/gateway/prices.toml` is a **verbatim copy** of agent-top's file, compiled into
  the binary. It is not edited here. A change is made in agent-top and copied with
  `make prices`.
- The **same rules** apply: the model id is lowercased, a leading `anthropic.` or
  `us.anthropic.` is dropped, the longest matching prefix wins, and cache-write prices
  default to 1.25x and 2x the input price unless a row sets them.
- A **user file** is merged over the table: a row with the same prefix replaces the
  built-in one, a new prefix is added. Its path is `$AW_PRICES`, or `$AW_HOME/prices.toml`.
  `aw prices` shows the effective table and where each row came from.
- A **test fails when the two copies differ**, if agent-top is checked out beside this
  repository. It is skipped otherwise.

Two deliberate differences from agent-top:

- **An unknown model is charged, not left unpriced.** agent-top reports and so never guesses.
  A budget must not be slipped under, so an unknown model is charged the highest rate of
  each kind in the table and its events carry `price_unknown`.
- **An invalid user file is an error.** agent-top ignores one with a warning. Here a
  silently ignored override would make every budget wrong.

## Consequences

- Cost and budgets are right for any model in the table, with no code change to add one.
- A model that is in neither file, such as a locally served one, is charged the highest rate
  until the user adds a row for it. That rate rose when the table grew: it is now set by the
  most expensive model of any vendor.
- Rows carry one price per model. A provider with time-of-day pricing is carried at its peak
  rate, so off-peak use is over-priced unless the user overrides it.
- Two copies can drift when only one repository is checked out. If a third project needs the
  table, it should become its own small shared source.
- The gateway gains a TOML dependency.
