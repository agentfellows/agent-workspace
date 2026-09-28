# M0: Local, single machine

- **Status:** 🟡 In progress
- **Goal:** Prove the core loop on one laptop. An owner runs a manifest, the harness works
  inside a sandbox through the gateway, the budget and clock are enforced, and everything
  lands in the ledger and shows in a live TUI.

## Scope

In: manifest parsing, JSONL ledger, Anthropic gateway with budgets, Docker and `none`
sandboxes, in-process lifecycle, `watch` TUI, CLI.

Out (later milestones): remote participants, network egress enforcement, model/MCP policy,
non-Anthropic providers, replay/summary, browser UI.

## Exit criteria

- [x] `aw manifest validate` catches schema errors, all at once
- [x] A harness in a sandbox reaches the model **only** via the gateway using a session token;
      the owner's key never enters the sandbox (end-to-end test with a fake harness)
- [x] Token and cost budgets stop further model requests; expiry stops requests and destroys the sandbox
- [x] Every lifecycle step and every metered response is in the ledger
- [x] `aw watch <id>` shows the timer, token/cost meters and a live event feed
- [x] Policies the sandbox can't enforce are recorded as `policy.unenforced`
- [ ] Manual run: real Claude Code in the Docker sandbox against the real API, with the budget
      tripping mid-session (checklist below)

## Work items

| Item | Package | Governing doc | Status |
|---|---|---|---|
| Manifest schema, defaults, strict validation | `internal/manifest` | [RFC 0001](../rfcs/0001-session-manifest.md) | ✅ |
| JSONL ledger writer/reader, offset polling | `internal/ledger` | [RFC 0002](../rfcs/0002-event-ledger.md), [ADR 0006](../decisions/0006-jsonl-ledger-for-m0.md) | ✅ |
| Gateway: token swap, SSE/JSON metering, pricing, budgets, expiry | `internal/gateway` | [RFC 0003](../rfcs/0003-model-gateway.md) | ✅ |
| Sandbox interface; Docker CLI and `none` providers | `internal/sandbox` | [ADR 0005](../decisions/0005-docker-cli-sandbox-for-m0.md) | ✅ |
| Lifecycle orchestration (`run`) | `internal/session` | [architecture §3](../architecture.md#3-session-lifecycle-m0) | ✅ |
| State fold from ledger | `internal/replay` | [RFC 0002](../rfcs/0002-event-ledger.md) | ✅ |
| `watch` TUI | `internal/tui` | [ADR 0003](../decisions/0003-charm-bubble-tea-for-the-tui.md), [ADR 0007](../decisions/0007-harness-owns-the-terminal-in-m0.md) | ✅ |
| CLI: `run`, `watch`, `sessions`, `events`, `manifest validate` | `cmd/aw` | — | ✅ |
| Sandbox image with Claude Code | `images/claude-code` | [ADR 0005](../decisions/0005-docker-cli-sandbox-for-m0.md) | ✅ (untested build) |
| Manual end-to-end run with real Claude Code | — | — | ⬜ |

## Manual verification checklist

```sh
make build image
export AW_UPSTREAM_API_KEY=sk-ant-...        # owner's key

# 1. No Docker: gateway + ledger + TUI
./bin/aw run -f examples/manifests/hello.yaml --sandbox=none
./bin/aw watch <ID>                         # second terminal

# 2. Docker sandbox
./bin/aw run -f examples/manifests/hello.yaml

# 3. Budget trip: set budget.cost_usd: 0.02 and ask Claude for something long
# 4. Expiry: set duration: 2m and wait
./bin/aw sessions
./bin/aw events <ID> | jq .
```

Things to check: Claude Code's first-run prompt about a custom API key; the rejection message
shown when the budget trips; `sandbox.removed` after exit; no `sk-ant` string in
`docker inspect aw-<ID>` while `--keep` is set.

## Known limitations (accepted for M0)

- Network egress is not restricted (container must reach the host gateway).
- Linux: pass `--gateway-addr <docker0 IP>:0` so containers can reach the gateway.
- Model and MCP allow-lists are recorded, not enforced.
- Only the Anthropic Messages API is metered. Codex/OpenCode against other providers won't work yet.
- Owner and participant share one machine and one terminal.
- The owner's upstream credential must be an Anthropic **API key**. A Claude subscription
  login (OAuth) can't be used through the gateway yet (RFC 0003 open question).
- Linux + Docker: the bind-mounted workspace is owned by the host user, while the image runs
  as `node` (uid 1000). Setup commands may fail to write if the UIDs differ. Docker Desktop on
  macOS doesn't have this issue.
- The sandbox image (`make image`) has not been test-built yet.
- The gateway counts overshoot from in-flight requests (bounded, see RFC 0003) and uses
  list prices as of 2026-06.
