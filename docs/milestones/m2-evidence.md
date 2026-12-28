# M2: Evidence

- **Status:** ⚪ Planned
- **Goal:** After a session, a reviewer can see *how* the work was done: a scrubbable
  timeline of prompts, agent actions, commands, file changes and test runs, plus a summary.

## Exit criteria

- [ ] `aw replay <id>` scrubs through the session timeline in the TUI
- [ ] `aw summary <id>` reports prompts, agent turns, tool calls, files read and
      modified, test runs and cost
- [ ] File changes and test runs are captured from the sandbox, not self-reported by the harness
- [ ] The ledger is tamper-evident (hash chain)

## Work items

| Item | Package | Doc |
|---|---|---|
| Capture prompts/responses and tool calls from model traffic | `internal/gateway` | RFC 0002 (`model.response`, `tool.*`) |
| Sandbox activity capture: commands, file changes, git commits | `internal/sandbox` | [RFC 0007](../rfcs/0007-timeline-and-summary.md) (draft) |
| Test-run detection | `internal/sandbox` | RFC 0007 |
| Timeline model and summary | `internal/replay` | RFC 0007 |
| Replay TUI | `internal/tui` | — |
| Ledger hash chain | `internal/ledger` | RFC 0002 open questions |
| Content retention and redaction policy | — | RFC 0002 open questions |
