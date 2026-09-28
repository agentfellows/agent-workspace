# ADR 0001: Record decisions as ADRs, designs as RFCs

- **Status:** Accepted
- **Date:** 2026-09-26

## Context

Agent Workspace is reusable infrastructure built as independent components. Its
design choices will be revisited as it grows from a single-machine prototype into a hosted
service, and the reasons behind them are easy to lose.

## Decision

We will keep three kinds of design documents in `docs/`:

- **ADRs** (`docs/decisions/`) in the lightweight Nygard format: context, decision,
  consequences. One decision per record, immutable once accepted, superseded rather than edited.
- **RFCs** (`docs/rfcs/`) for the design of a component or interface. They are mutable while
  in `Draft` and describe the design as intended.
- **Milestones** (`docs/milestones/`) that tie RFCs and ADRs to deliverable work and exit criteria.

`docs/architecture.md` is the living overview that links to all three.

## Consequences

- Reviewers can see *why* the code is shaped the way it is.
- It costs a little writing per decision. Keep ADRs short: a page at most.
- Code comments point to the governing RFC/ADR instead of repeating rationale.
