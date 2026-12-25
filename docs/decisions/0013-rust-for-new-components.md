# ADR 0013: Rust for new components, Go replaced one component at a time

- **Status:** Superseded by [ADR 0014](0014-stay-with-go.md)
- **Date:** 2026-10-08
- **Supersedes:** [ADR 0002](0002-go-as-implementation-language.md), for new work

## Context

Agent Workspace is written in Go ([ADR 0002](0002-go-as-implementation-language.md)), which considered Go and Rust and chose Go for its proxy library, the Go-native container clients and Charm's terminal libraries. Its maintainer's other projects are written in Rust, and its maintainer reviews and learns from every line, so two languages double what has to be understood to maintain it.

The Rust equivalents are mature: `hyper` and `axum` for the gateway and edge proxies, `bollard` for Docker, `rusqlite` for the store, `ratatui` for the terminal UI, and the official MCP SDK `rmcp` for `aw-tool`. Agent Workspace works and is used through its HTTP API, which is the boundary every application depends on.

## Decision

New components of Agent Workspace are written in Rust. Existing Go components are replaced one at a time, each behind the same HTTP API and the same SQLite store, and only when the Rust component passes the Go component's tests and an end-to-end test against the unchanged API. A bounded component goes first: the ledger store, or `aw-tool`.

The Go SDK (`sdk/go`) is kept for Go applications for as long as they use it. A Rust SDK is added as a client of the same API.

The code is plain Rust, written to be read: concrete types and plain functions; generics, traits and macros only where they remove real repetition; few dependencies with minimal features; no `unsafe` outside what a system call needs.

## Consequences

- For a while the repository holds two languages, joined only by the HTTP API, the store's schema and the sandbox images. No component calls across languages in process.
- Each replacement is its own milestone, with its own exit criteria.
- The single static binary is kept: Rust builds one as well.
- If a component cannot be shown to behave the same in Rust, its Go version stays.
