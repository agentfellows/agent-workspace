# M1: Delegation

- **Status:** ⚪ Planned
- **Goal:** Someone other than the owner can join a session from their own machine, and
  every manifest policy that M0 records as unenforced is enforced.

## Exit criteria

- [ ] The owner creates a session and gets a join code; a participant joins from another machine
- [ ] The owner watches the participant's terminal live, read-only
- [ ] Sessions can be revoked; join tokens are short-lived and single-use
- [ ] Sandbox egress is denied except via the gateway and the manifest allow-list
- [ ] Model allow-list and MCP allow-list are enforced
- [ ] A second provider (OpenAI API, for Codex) is metered under the same budget
- [ ] No `policy.unenforced` events for a Docker session using the reference manifest

## Work items

| Item | Package | Doc |
|---|---|---|
| Control plane as a long-running service; session CRUD API | `internal/controlplane` | [RFC 0004](../rfcs/0004-platform-api-and-sdks.md) |
| Join tokens, revoke, `session.revoked` | `internal/controlplane` | [RFC 0004](../rfcs/0004-platform-api-and-sdks.md) |
| Relay: PTY streaming, reconnect, observers | `internal/relay` | RFC 0005 (to write) |
| SSH join with Charm Wish (`ssh join@host` with a code) | `internal/relay` | RFC 0005 |
| Participant TUI: embedded harness terminal + timer/usage bar | `internal/tui` | supersedes ADR 0007 |
| Internal Docker network, gateway inside it, egress proxy | `internal/sandbox`, `internal/gateway` | RFC 0006 (to write) |
| Gateway model/MCP policy | `internal/gateway` | RFC 0003 open questions |
| OpenAI metering adapter | `internal/gateway` | RFC 0003 |
| TLS for the gateway and relay | — | — |
