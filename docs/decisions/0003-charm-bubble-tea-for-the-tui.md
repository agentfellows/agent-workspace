# ADR 0003: Charm (Bubble Tea, Lip Gloss) for the TUI

- **Status:** Accepted
- **Date:** 2026-09-26

## Context

The first interface is a terminal UI for owners (create, watch, replay) and participants.
The Go options are Charm's **Bubble Tea** (an Elm-style model/update/view loop, with Lip Gloss
for styling and Bubbles for widgets) and **tview** (a traditional widget toolkit).

## Decision

We will use Bubble Tea and Lip Gloss, starting on the stable v1 line.

- The model/update/view loop suits our use: a view that is a pure function of ledger state
  (`internal/replay`) plus a poll/tick message is easy to test without a real terminal.
- Charm's **Wish** can later serve the same Bubble Tea programs over SSH, which gives us
  "join a session with `ssh`" without building a browser client.

## Consequences

- Views are tested by rendering the model to a string (`internal/tui/watch_test.go`).
- Moving to Bubble Tea v2 later is a mechanical migration, not a redesign.
- Showing a harness's full-screen terminal *inside* a Bubble Tea pane needs a terminal
  emulator component. This is deferred; see [ADR 0007](0007-harness-owns-the-terminal-in-m0.md).
