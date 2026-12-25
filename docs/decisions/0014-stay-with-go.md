# ADR 0014: Agent Workspace stays in Go

- **Status:** Accepted
- **Date:** 2026-12-25
- **Supersedes:** [ADR 0013](0013-rust-for-new-components.md)

## Context

[ADR 0013](0013-rust-for-new-components.md) said new components would be written in Rust, and the Go ones replaced one at a time. Since then no component has been written in Rust or replaced. The only Rust here is the SDK in `sdk/rust`, for applications written in Rust.

The next large piece of work is the relay ([RFC 0005](../rfcs/0005-relay-and-joining.md)). Its design is in Go and builds on Go libraries, such as Charm's Wish for joining over SSH. Writing it in Rust would mean designing it again, and a second language in the core.

## Decision

We will keep writing Agent Workspace in Go, new components included, and will not replace the Go ones with Rust. The reasons in [ADR 0002](0002-go-as-implementation-language.md) hold again.

The Rust SDK stays, as a client of the HTTP API beside the Go one.

## Consequences

- The core has one language to learn, build and test.
- RFC 0005 keeps its design in Go.
- [RFC 0017](../rfcs/0017-virtual-machine-sandbox.md) planned `aw-vm`, a small program of its own, in Rust. Its language must be decided again before it is built. Go needs cgo to call Apple's framework.
- Less is checked at compile time than in Rust, as ADR 0002 says, so the sandbox and gateway go on relying on tests.
