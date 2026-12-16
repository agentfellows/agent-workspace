# Agent Workspace

Open-source infrastructure for **delegated agent sessions**: an owner defines a workspace
(codebase, AI coding agent, time limit, budget, network and tool rules), hands it to a
person, and gets back a complete record of what happened. The owner's model key never
reaches the participant; every limit is enforced outside the agent.

## Objective

Be the platform that applications build on to hand people an AI coding agent under their
rules: assessments, training, company rollouts, contractor access, product trials.

- **No application concepts in the core.** No candidates, students, courses, scores or
  customers' customers. Applications use the public API and SDKs only (ADR 0008).
- **Participants are opaque IDs** chosen by the application; no names or emails. The
  platform never contacts participants; it returns join tokens and links (ADR 0009).
- **Enforce everything outside the harness** (ADR 0004). Record anything that isn't
  enforced as a `policy.unenforced` event.
- **Public API discipline:** version and document the API as if outside developers use it.

## Roadmap

Source of truth: [docs/milestones/](docs/milestones/). In short:

| Milestone | Goal | Status |
|---|---|---|
| M0 Local | manifest → sandbox → gateway → ledger → `aw watch` on one machine | Done |
| M1 Delegation | control plane service, relay (embedded terminal, hosted link, SSH), join tokens, revoke, egress and model/MCP enforcement, OpenAI metering | Planned |
| M2 Evidence | timeline and summary data, sandbox activity capture, tamper-evident ledger | Planned |
| M3 Public API and SDKs | tenants, templates, server and embed SDKs, webhooks, usage metering, spend caps | Planned |

Next RFCs to write: 0005 relay and joining, 0006 sandbox network policy (also evaluates a
hosted sandbox provider as a `sandbox.Provider`), 0007 timeline and summary.

## Conventions

- **Record decisions in docs as they're made:** ADRs in `docs/decisions/` (immutable once
  accepted; supersede instead), RFCs in `docs/rfcs/`, milestone status and known
  limitations in `docs/milestones/`. Update the index tables.
- **Measurements** behind an RFC go in `bench/`, a folder each: the scripts, every
  trial's output, rounds set aside included, and a README indexing the rounds.
- **Rust for new components** (ADR 0013). Existing Go components are replaced one at a time,
  behind the same HTTP API and store, once the Rust one passes the Go one's tests.
- Go, while it remains: module `github.com/agentfellows/agent-workspace`, CLI `aw` (`cmd/aw`), one
  package per component under `internal/`. Public SDK packages live under `sdk/`.
- The Rust SDK is `sdk/rust` (crate `agent-workspace`). Its contract tests build `aw` and run
  a real `aw serve --sandbox none`; run them with `cargo test` there.
- Before finishing: `gofmt -l .`, `go vet ./...`, `go test ./...`.
- Environment: `AW_HOME` (state, default `~/.agent-workspace`), `AW_UPSTREAM_API_KEY`.
- License: Apache 2.0, provisional until the repository is made public.

## Commit messages

[Conventional Commits](https://www.conventionalcommits.org), checked by a `commit-msg` hook in `.githooks/`. Enable it once per clone: `git config core.hooksPath .githooks`. Commits made before 2026-10-06 used an older style and stay as they are.

- **Form:** `type(scope): description`. Types: `feat`, `fix`, `docs`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, `revert`, `style`. The scope is optional, lowercase, and names the part changed. A `!` before the colon marks a breaking change.
- **Description:** imperative, lowercase unless it starts with a name, no full stop. The whole subject is at most 72 characters.
- **Examples:** `feat(aw-tool): speak MCP to every tool service`, `fix(gateway): enforce the session model`, `docs: record RFC 0014`.
- **Name the governing record** in the description when there is one.
- **Body,** after a blank line, wrapped at 72: why the change was made, and what the diff does not show (a decision, a finding, a check that was run). Leave it out only when the subject says everything.
- **One topic per commit.** Split mixed work into separate commits, and keep them separate when merging (rebase, not squash).
- **No attribution lines:** no `Co-Authored-By`, no "Generated with" footers. Commits are authored by the owner alone. The hook refuses them.
- **Never name the private applications that use this project.** List them, one per line, in `.git/forbidden-names`, a local file that is not committed, and the hook refuses any message that names them.

## Idiomatic, plain Rust

The maintainer reads this code to learn Rust:

- Write idiomatic Rust, kept plain. Use the standard idioms freely: `Result` and `?`, enums with `match`, `Option`, iterators, derives, the standard traits, and a trait where callers must plug something in. Do not add our own generic abstractions, trait hierarchies or macros until a second real use needs them. When two forms are equally idiomatic, choose the clearer one.
- Explicit types at public boundaries and wherever inference would hide what something is. Small modules. No `unsafe` outside what a system call needs.
- Comments say why, and explain a construct a newcomer may not know the first time a file uses it.
- Few dependencies with minimal features, and the same ones as the maintainer's other Rust projects where they fit.
- Before finishing: `cargo fmt`, `cargo clippy --all-targets -- -D warnings`, `cargo test`. While working: `cargo check`. Builds are capped at 4 parallel jobs in `.cargo/config.toml`.
