# RFC 0013: Tool services through the gateway

- **Status:** Accepted · implemented. Its simple tool protocol is superseded by [RFC 0014](0014-mcp-tool-services.md): every tool service now speaks MCP, and `aw-tool` is an MCP client.
- **Created:** 2026-10-05
- **Component:** `internal/gateway`, `internal/edge`, `internal/manifest`, `internal/session`, `images/shared/aw-tool`
- **Related:** [How aw-tool works](../aw-tool.md) (the picture page), [RFC 0003](0003-model-gateway.md) (the gateway), [RFC 0006](0006-sandbox-network-policy.md) (the edge, and its §8 on MCP), [RFC 0011](0011-harness-settings.md), [RFC 0012](0012-thin-harnesses.md)

## Summary

An application can give its agent tools of its own: a service the agent calls, reached
through the session's gateway at `$ANTHROPIC_BASE_URL/tools/<name>/`. The gateway checks
the session token, forwards the call with the service's own token and the session's ID,
and records it without its contents. The agent reaches it two ways: MCP, for harnesses
that speak it, and the `aw-tool` command, in every image, for any harness with a shell.

## Motivation

An application's own actions (creating a task, sending a message, asking for approval)
must be typed calls it can inspect, decide on and record, not shell commands the agent
improvises. Those calls need a way out of the sandbox, and today there is none:

- The edge forwards only the model API to the gateway, and refuses private and local
  addresses, so a service on the owner's machine is unreachable on purpose.
- `tools.mcp.allow` is recorded as `policy.unenforced`; RFC 0006 §8 planned to allowlist
  remote MCP URLs, which does not help with a service on the owner's side.
- pi, a default harness (RFC 0012), deliberately does not speak MCP. Its way is command-line
  tools with descriptions.

## Design

### The picture

```text
 sandbox                              edge                 gateway (aw, owner side)            the application
 ───────                              ────                 ────────────────────────            ───────────────
 Claude Code ── MCP  ─┐
 OpenCode    ── MCP  ─┼─► $ANTHROPIC_BASE_URL/tools/company/... ─► session token ok? clock ok?
 pi  ── aw-tool ──────┘     (session token)                    service "company" in the manifest?
                                                               forward with:                ─► http://127.0.0.1:7070/tools/...
                                                                 Authorization: Bearer <service token>
                                                                 X-Agent-Workspace-Session: <id>
                                                               record tool.request (no contents)
```

### The manifest

```yaml
tools:
  services:
    - name: company                         # a-z, 0-9, '-'; unique
      url: http://127.0.0.1:7070/tools      # on the owner's side; the gateway calls it
      token: <per-session secret>           # sent to the service, never to the sandbox, never recorded
      mcp: true                             # the service speaks MCP at <url>/mcp
```

The manifest comes from the application, which is trusted. The token lets the service know
the call came through this session's gateway; the session ID says which session.

### The gateway

- `/tools/<name>/<path>` is forwarded to `<url>/<path>`, any method, streamed both ways.
- The session token is checked as for the model. The session's clock applies; its model
  budget does not, because a tool call is not model use.
- The forwarded call carries `Authorization: Bearer <token>` and
  `X-Agent-Workspace-Session`, and never the session token or the edge secret.
- An unknown service is refused with `404` and `gateway.rejected`.
- Every call is recorded as `tool.request` with the service, method, path, status and byte
  counts, never the body.

The edge forwards `/tools/` to the gateway as it forwards `/v1/`.

### The simple tool protocol, and `aw-tool`

For harnesses without MCP, a service also answers two plain HTTP calls:

| Call | Answers |
|---|---|
| `GET <url>/tools` | `{"tools": [{"name", "description", "input_schema"}]}` |
| `POST <url>/call` with `{"tool", "arguments"}` | `{"result": ...}`, or an error status with `{"error": {"code", "message"}}` |

`aw-tool`, in every image, speaks it:

```sh
aw-tool                                    # the services this session may call
aw-tool company                            # a service's tools
aw-tool company report.submit '{"summary": "done"}'
```

It reads `AW_TOOLS` (the service names), `ANTHROPIC_BASE_URL` and the session token from the
environment, prints the result as JSON, and exits non-zero on a refusal.

### MCP

For a service with `mcp: true`:

- **Claude Code** gets `--mcp-config` with an `http` server at
  `${ANTHROPIC_BASE_URL}/tools/<name>/mcp` and the header
  `Authorization: Bearer ${ANTHROPIC_API_KEY}`. Claude Code expands the variables, so the
  recorded `argv` holds neither the address nor any token.
- **OpenCode** gets a `remote` MCP server in `OPENCODE_CONFIG_CONTENT`, filled in from the
  environment the same way.
- **pi** uses `aw-tool`.

## Alternatives considered

- **Allowlisting the service's address at the edge.** The edge refuses private addresses by
  design, and the service would then see calls with no session identity.
- **MCP only.** pi would have no way in, short of a third-party extension.
- **Putting the token in the sandbox.** Anything the agent holds can leak; the gateway adds
  it outside.

## Security considerations

- The service token never enters the sandbox or the record. The session token never reaches
  the service.
- The service must check the token: it is how it knows a call came through this session's
  gateway and not from anywhere else.
- Tool calls are not metered as model use, so a session with no model budget left can
  still call tools until its clock runs out. A service that costs money must apply its own
  limits; the application decides.
- `aw-tool` and the MCP configuration use the session token the harness already holds,
  which is valid only at this gateway.

## Implementation status

Built on 2026-10-05, with tests for the manifest, each harness's configuration, the gateway
(tokens, session ID, record, unknown service, expiry, and a spent model budget not
blocking tools), and a session in which a harness runs the real `aw-tool` through a live
gateway.

Checked in the Docker sandbox with egress denied: pi on `qwen2.5:7b` ran
`aw-tool company time.now`, the call went through the edge and gateway to a service on the
owner's machine, which received its own token and the session's ID, and the agent replied
with the value the service returned. Claude Code's and OpenCode's MCP configurations are
checked by tests; a real MCP server is checked by the first application to use one.
