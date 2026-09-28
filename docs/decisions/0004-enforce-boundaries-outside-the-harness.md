# ADR 0004: Enforce every boundary outside the harness

- **Status:** Accepted
- **Date:** 2026-09-26

## Context

Harnesses such as Claude Code or Codex were built for one trusted user on their own machine.
In a delegated session the person driving the harness is not the person paying for it, and
the harness may be prompt-injected or deliberately misused. Harness-level settings (permission
modes, system prompts, config files) are controlled by whoever is running the harness.

## Decision

The harness is untrusted. Every policy in a manifest is enforced by a component the harness
cannot modify:

| Policy | Enforced by |
|---|---|
| Model credential | Gateway: the harness only ever holds a per-session token |
| Budget, expiry | Gateway (rejects requests) and control plane (destroys the sandbox) |
| Filesystem | Sandbox mount boundary |
| Network egress | Sandbox network plus an egress proxy |
| Model / MCP allow-lists | Gateway request policy |

When a sandbox provider can't enforce a policy, the control plane records a
`policy.unenforced` event. It never fails silently.

## Consequences

- We never implement a boundary by asking the agent nicely (a prompt or a harness setting).
- Some policies need real infrastructure (egress proxy, request rewriting) before they can be
  offered. Until then they are visibly marked as unenforced.
- The ledger can be trusted as evidence because only trusted components write to it.
