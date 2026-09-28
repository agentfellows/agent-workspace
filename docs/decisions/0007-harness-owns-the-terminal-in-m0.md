# ADR 0007: In M0 the harness owns the terminal; observing is a separate TUI

- **Status:** Accepted
- **Date:** 2026-09-26

## Context

The README sketches a participant view with the harness above and a timer/usage bar below.
Harnesses like Claude Code are full-screen TUIs themselves. Embedding one inside a Bubble Tea
layout needs a virtual terminal emulator to re-render its output, plus resize and
input-forwarding logic. That's the relay's job (M1).

## Decision

In M0:

- `aw run` hands the whole terminal to the harness (`docker exec -it`) and prints a
  one-line summary on exit.
- `aw watch <id>` is a separate Bubble Tea program that shows the timer, token and cost
  meters, and a live event feed, derived entirely from the ledger. It runs in a second terminal.

## Consequences

- M0 gets a working loop quickly, and `watch` is the first real observer view, which M1 turns
  into the owner's remote view.
- The participant doesn't see their remaining budget in-band until M1. The harness surfaces
  budget/expiry rejections from the gateway as API errors.
