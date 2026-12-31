# M1: Delegation

- **Status:** 🟡 In progress
- **Goal:** Someone other than the owner can join a session from their own machine, and
  every manifest policy that M0 records as unenforced is enforced.

## Exit criteria

- [x] The owner creates a session and gets a join code; a participant joins from another machine
      (from a browser or over SSH) and keeps working through a dropped connection or a relay restart
      (from a browser, through a dropped connection: built 2026-12-25; through a restart of `aw serve`, with Docker and Apple's containers: built 2026-12-27, [RFC 0034](../rfcs/0034-shared-sessions-survive-a-restart.md); over SSH: built 2026-12-31)
- [x] The owner watches the participant's terminal live, read-only (built 2026-12-25)
- [x] Sessions can be revoked; join tokens are short-lived and single-use (built 2026-12-25)
- [x] Sandbox egress is denied except via the gateway and the manifest allow-list (built
      2026-10-04; see RFC 0006's implementation status for what is left)
- [x] Model allow-list and MCP allow-list are enforced (models: [RFC 0011](../rfcs/0011-harness-settings.md); the tools of an MCP server: built 2026-12-30, [RFC 0013](../rfcs/0013-tool-services.md#naming-the-tools))
- [x] A second provider (OpenAI API, for Codex) is metered under the same budget. Checked with a stand-in for OpenAI, not with a real key
- [ ] No `policy.unenforced` events for a Docker session using the reference manifest

## Work items

| Item | Package | Doc |
|---|---|---|
| Control plane as a long-running service; session CRUD API | `internal/controlplane`, `sdk/go` | [RFC 0004](../rfcs/0004-platform-api-and-sdks.md), slice 1 ✅ for headless sessions (`aw serve`) |
| Join tokens, revoke, `session.revoked` | `internal/controlplane` | [RFC 0004](../rfcs/0004-platform-api-and-sdks.md); ✅ |
| In-sandbox shim that owns the PTY (`aw-shim`) | `cmd/aw-shim`, `internal/shim` | [RFC 0005](../rfcs/0005-relay-and-joining.md) ✅ |
| Relay: attach protocol, one controller + observers, snapshots, reconnect via resume lease | `internal/relay` | [RFC 0005](../rfcs/0005-relay-and-joining.md) ✅ |
| Embed SDK (`<aw-terminal>`) and hosted join page | `sdk/embed`, `internal/relay` | RFC 0005 ✅ |
| Joining over SSH: `ssh <session>@<host>` and a one-time code | `internal/sshjoin`, `internal/relay` | RFC 0005 ✅; supersedes ADR 0007 for remote sessions |
| Output filtering (OSC 52 etc.) and asciicast recording | `internal/relay` | RFC 0005 ✅ |
| Per-session internal network and edge (model forwarder, allow-list proxy, DNS) | `internal/sandbox`, `internal/edge` | [RFC 0006](../rfcs/0006-sandbox-network-policy.md) |
| Allow-list syntax and validation (`network.allow`, `max_egress_mb`) | `internal/manifest` | RFC 0006 |
| Network events (`network.allowed`, `network.blocked`, …) | `internal/edge` | RFC 0006 |
| Evaluate hosted sandbox providers against RFC 0006 §10 criteria | — | RFC 0006; [RFC 0033](../rfcs/0033-running-in-the-cloud.md) sets the trials, AWS first |
| What every sandbox on another machine needs: files in and out, a password on the edge's proxy, commands through `aw-shim` | `internal/archive`, `internal/remote`, `internal/sandbox`, `internal/edge` | [RFC 0033](../rfcs/0033-running-in-the-cloud.md), step 4 ✅ |
| Sandboxes as AWS Lambda MicroVMs, `aw serve --sandbox lambda` | `internal/sandbox`, `deploy/aws` | [RFC 0033](../rfcs/0033-running-in-the-cloud.md), step 5: built, and checked on AWS on 2026-12-28 |
| Gateway model/MCP policy | `internal/gateway` | [RFC 0011](../rfcs/0011-harness-settings.md), [RFC 0013](../rfcs/0013-tool-services.md#naming-the-tools) ✅ |
| OpenAI metering adapter | `internal/gateway` | [RFC 0038](../rfcs/0038-openai-models-and-codex.md) ✅, not yet with a real key |
| TLS for the gateway and relay | — | — |
