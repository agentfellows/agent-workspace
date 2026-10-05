# RFC 0014: Tool services speak MCP, and aw-tool is an MCP client

- **Status:** Accepted · implemented
- **Created:** 2026-10-06
- **Component:** `cmd/aw-tool`, `internal/session`, `internal/manifest`, `images/`, `examples/tool-service`
- **Supersedes:** the simple tool protocol of [RFC 0013](0013-tool-services.md) (`GET /tools`, `POST /call`). The rest of RFC 0013, the gateway and how it forwards, stands.
- **Related:** [How aw-tool works](../aw-tool.md) (the picture page), [RFC 0012](0012-thin-harnesses.md) (pi)

## Summary

Every tool service is an MCP server at `<url>/mcp`, speaking streamable HTTP. There is no
second protocol. Harnesses that speak MCP, Claude Code and OpenCode, are configured for
every service. `aw-tool`, in every image, becomes a small Go MCP client for harnesses that
do not, such as pi. An application writes its tool service with any MCP SDK and checks one
header.

## Motivation

RFC 0013 gave a service two ways in: MCP, and a simple protocol of two plain HTTP calls
spoken by a Node.js `aw-tool`. Building the first application on it showed the cost:

- **Two protocols to write and keep in step.** The application implemented the same
  catalogue twice, with two sets of errors and two tests.
- **The simple protocol was ours alone.** No SDK, no inspector, no other client spoke it.
  MCP has official SDKs in many languages, with typed tools, schema inference and
  argument validation.
- **The client was a script.** It needed Node.js in the image and could not be tested with
  the Go code.

Existing MCP command-line clients were considered: `mcptools` (Go) cannot add a custom
header, and `cli-mcp` (Python) needs Python, which the images do not have. The gateway
needs only the session token in the `Authorization` header, so a small client of our own,
built on the official Go SDK, is the shortest path.

## Design

### The picture

```text
 sandbox                                edge          gateway (aw, owner side)          the application
 ───────                                ────          ────────────────────────          ───────────────
 Claude Code ── MCP ─────────┐
 OpenCode    ── MCP ─────────┼──► $ANTHROPIC_BASE_URL/tools/<name>/mcp ──► checks, adds ──► MCP server at
 pi ── aw-tool (MCP client) ─┘       (session token)                         service token    <url>/mcp
                                                                             and session ID
```

Every path is MCP over streamable HTTP. The gateway is unchanged: it forwards
`/tools/<name>/<path>` to `<url>/<path>` and records each request as `tool.request`.

### The service

An MCP server at `<url>/mcp` that:

- checks `Authorization: Bearer <token>` against the token in the manifest, and refuses
  anything else;
- may read `X-Agent-Workspace-Session` to know which session is calling;
- should run stateless (no `Mcp-Session-Id` kept between requests), because each
  `aw-tool` command is a fresh connection. With the official Go SDK this is
  `StreamableHTTPOptions{Stateless: true}`.

`examples/tool-service` is a complete one in about 70 lines.

### The harnesses

| Harness | How it reaches a service |
|---|---|
| Claude Code | `--mcp-config` with an `http` server per service, `${ANTHROPIC_BASE_URL}` and `${ANTHROPIC_API_KEY}` expanded by Claude Code |
| OpenCode | a `remote` MCP server per service in `OPENCODE_CONFIG_CONTENT`, `{env:...}` expanded by OpenCode |
| pi, or any harness with a shell | `aw-tool` |

Before, only services with `mcp: true` were configured. Now all are.

### aw-tool

`cmd/aw-tool`, built by `make image` as a static Linux binary into `images/shared/aw-tool`
and copied into every image. Its command line is unchanged:

```sh
aw-tool                                   # the services this session may call
aw-tool <service>                         # tools/list
aw-tool <service> <tool> ['<JSON>' | -]   # tools/call
```

Each command connects to `$ANTHROPIC_BASE_URL/tools/<service>/mcp` with the session token,
initializes, makes one call and closes. It prints the structured result as JSON, or the
text content when there is none. Exit 2 is an error the service answered (a tool error, an
unknown tool, arguments that fail the tool's schema); exit 1 is a call that never reached
it.

### The manifest

`mcp` is still accepted on a tool service, so manifests written for RFC 0013 keep working,
and is ignored.

## Alternatives considered

- **Keep both protocols.** Every application would write its tools twice.
- **An existing MCP CLI.** None found could add the `Authorization` header and run without
  a runtime the images lack.
- **A per-agent extension for pi.** It would be pi-only; `aw-tool` works in any shell.
- **Keep `aw-tool` in Node.js, speaking MCP.** It would need the TypeScript SDK in every
  image, and could not be tested with the rest of the Go code.

## Security considerations

Unchanged from RFC 0013. The service token stays outside the sandbox; the session token
reaches only the gateway; the service must check its token. A stateless service holds no
MCP session that could outlive the Agent Workspace session.

## Implementation status

Built on 2026-10-06, with tests for `aw-tool` against a real MCP server (listing, calling,
stdin, tool errors, schema errors, unknown tools, the header it sends), each harness's
configuration, and `TestToolServiceThroughTheGateway`: a harness in a real session runs the
real `aw-tool` binary through a live gateway to an MCP server.

Checked in the Docker sandbox with egress denied on 2026-10-06: pi on the local
`qwen2.5:7b` ran `aw-tool company time_now` against `examples/tool-service`; the gateway
recorded two `tool.request` events (`initialize`, then `tools/call`), both `200`, and the
agent replied with the time the service returned. Asked to pass JSON arguments, the same
model fumbled the shell quoting and never ran the command; a model limit, not the client's.
