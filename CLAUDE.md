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
| M1 Delegation | control plane service, relay (embedded terminal, hosted link, SSH), join tokens, revoke, egress and model/MCP enforcement, OpenAI metering | In progress: sharing from a browser and over SSH built |
| M2 Evidence | telemetry to any OpenTelemetry collector, labels, tamper-evident ledger | In progress: telemetry and labels built |
| M3 Public API and SDKs | several applications on one service: keys, spending caps, usage, webhooks, SDKs in TypeScript and Python ([RFC 0036](docs/rfcs/0036-several-applications.md)) | Done: checked on one machine, not on a cloud ([guide](docs/building-an-application.md)) |
| M4 Fleet | one server, many workers that connect out to it, record in Postgres ([RFC 0035](docs/rfcs/0035-a-fleet-of-workers.md), accepted) | Done: checked on rented machines and on EKS ([guide](docs/fleet.md)) |

`--sandbox lambda` ([RFC 0033](docs/rfcs/0033-running-in-the-cloud.md)) was checked on AWS on
2026-12-28. AWS costs money, so run it there only on the maintainer's word. After any change to
it, `deploy/aws/test-local.sh` is to pass.
`aw serve` and its sandboxes run in the same place, both local or both in
the cloud. [RFC 0007](docs/rfcs/0007-telemetry.md)
(telemetry) is built. The fleet ([RFC 0035](docs/rfcs/0035-a-fleet-of-workers.md)) is built too. After changing `deploy/kubernetes`, run its `test-local.sh`.

## Conventions

- **Record decisions in docs as they're made:** ADRs in `docs/decisions/` (immutable once
  accepted; supersede instead), RFCs in `docs/rfcs/`, milestone status and known
  limitations in `docs/milestones/`. Update the index tables.
- **Measurements** behind an RFC go in `bench/`, a folder each: the scripts, every
  trial's output, rounds set aside included, and a README indexing the rounds.
- **Go for every component,** new ones included (ADR 0014). Module
  `github.com/agentfellows/agent-workspace`, CLI `aw` (`cmd/aw`), one package per component
  under `internal/`. Public SDK packages live under `sdk/`.
- The Rust SDK is `sdk/rust` (crate `agent-workspace`). Its contract tests build `aw` and run
  a real `aw serve --sandbox none`; run them with `cargo test` there.
- Before finishing: `gofmt -l .`, `go vet ./...`, `go test ./...`.
- After changing `sdk/go/types.go` or an address of the API: `make api`. It writes `docs/openapi.json`
  and the types of the TypeScript and Python SDKs. New addresses go in `internal/apigen/api.go`.
- Tests of those SDKs: `npm test` in `sdk/typescript`, `python3 -m unittest` in `sdk/python`. After changing what their packages hold: `sdk/check-packages.sh`.
- What a user of an SDK would notice goes in `CHANGELOG.md`, in the same change.
- **Nothing outside `internal/sandbox` assumes Docker,** or a disk shared with the sandbox, and
  nothing in it knows about models (ADR 0010). After changing it, run what every provider must
  pass on real sandboxes: `make edge-image`, then
  `AW_TEST_DOCKER=1 go test ./internal/sandbox -run TestProvidersConform`, and with
  `AW_TEST_APPLE=1` on a Mac that has Apple's containers.
- After changing an agent's version or how it is started: `make image`, then
  `AW_TEST_AGENTS="claude-code opencode pi kodelet goose codex" go test ./internal/session -run 'TestAgents$'`. It runs a real session with each against a stand-in model. `images/versions.sh` lists the newest versions.
- The fleet's tests need a Postgres: `AW_TEST_POSTGRES=postgres://… go test ./internal/fleet`. They are skipped without one.
- Environment: `AW_HOME` (state, default `~/.agent-workspace`), `AW_UPSTREAM_API_KEY`.
- License: Apache 2.0. The repository is public: nothing private goes in it, its issues or its
  pull requests.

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

## Idiomatic, plain Rust (the SDK in `sdk/rust`)

The maintainer reads this code to learn Rust:

- Write idiomatic Rust, kept plain. Use the standard idioms freely: `Result` and `?`, enums with `match`, `Option`, iterators, derives, the standard traits, and a trait where callers must plug something in. Do not add our own generic abstractions, trait hierarchies or macros until a second real use needs them. When two forms are equally idiomatic, choose the clearer one.
- Explicit types at public boundaries and wherever inference would hide what something is. Small modules. No `unsafe` outside what a system call needs.
- Comments say why, and explain a construct a newcomer may not know the first time a file uses it.
- Few dependencies with minimal features, and the same ones as the maintainer's other Rust projects where they fit.
- Before finishing: `cargo fmt`, `cargo clippy --all-targets -- -D warnings`, `cargo test`. While working: `cargo check`. Builds are capped at 4 parallel jobs in `.cargo/config.toml`.
