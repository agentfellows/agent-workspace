# ADR 0002: Go as the implementation language

- **Status:** Accepted. [ADR 0013](0013-rust-for-new-components.md) superseded it for new work until [ADR 0014](0014-stay-with-go.md)
- **Date:** 2026-09-26

## Context

The components are infrastructure: an HTTP reverse proxy with streaming, sandbox and
container orchestration, PTY handling, an event log, and a terminal UI. We want single-binary
distribution and a small team moving fast. The languages we considered were Go and Rust.

## Decision

We will write Agent Workspace in Go.

- `net/http/httputil.ReverseProxy` covers most of the gateway, including SSE streaming.
- The container ecosystem is Go-native: the Docker/containerd clients and the Firecracker SDK.
- `creack/pty` and Charm's libraries (Bubble Tea, Wish) cover the PTY, TUI and SSH-join needs.
- A single static binary per platform, fast compiles, and a simple concurrency model.

## Consequences

- Less compile-time safety than Rust for the sandbox and gateway code, so we lean on tests,
  especially end-to-end tests with fake harnesses and fake upstreams.
- Minimum Go version is kept modest (`go 1.23` in `go.mod`) so contributors aren't forced onto
  the newest toolchain.
