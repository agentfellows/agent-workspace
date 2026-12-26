# Architecture Decision Records

Each ADR records one decision and why. Accepted ADRs are not edited; a new one supersedes
it. Template: [0000-template.md](0000-template.md).

| # | Decision | Status |
|---|---|---|
| [0001](0001-record-architecture-decisions.md) | Record decisions as ADRs, designs as RFCs | Accepted |
| [0002](0002-go-as-implementation-language.md) | Go as the implementation language | Accepted; confirmed by 0014 |
| [0003](0003-charm-bubble-tea-for-the-tui.md) | Charm (Bubble Tea, Lip Gloss) for the TUI | Accepted |
| [0004](0004-enforce-boundaries-outside-the-harness.md) | Enforce every boundary outside the harness | Accepted |
| [0005](0005-docker-cli-sandbox-for-m0.md) | Docker, driven via its CLI, as the M0 sandbox | Accepted |
| [0006](0006-jsonl-ledger-for-m0.md) | One JSONL file per session as the M0 ledger | Superseded by 0012 |
| [0007](0007-harness-owns-the-terminal-in-m0.md) | In M0 the harness owns the terminal; observing is a separate TUI | Accepted |
| [0008](0008-standalone-open-source-platform.md) | A standalone, open-source platform with applications on top | Accepted |
| [0009](0009-participants-and-joining.md) | Participants are opaque; applications deliver joins | Accepted |
| [0010](0010-sandbox-interface-free-of-docker-assumptions.md) | Keep the sandbox interface free of Docker's assumptions | Accepted |
| [0011](0011-price-table-shared-with-agent-top.md) | The price table is a copy of agent-top's | Accepted |
| [0012](0012-sqlite-store.md) | Session ledgers in one SQLite database, behind a store interface | Accepted |
| [0013](0013-rust-for-new-components.md) | Rust for new components, Go replaced one component at a time | Superseded by 0014 |
| [0014](0014-stay-with-go.md) | Agent Workspace stays in Go | Accepted |
