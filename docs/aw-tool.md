# How aw-tool works

Status: living document · Last updated: 2026-10-05
Related: [RFC 0014](rfcs/0014-mcp-tool-services.md) (tool services speak MCP), [RFC 0013](rfcs/0013-tool-services.md) (the gateway forwarding), [RFC 0012](rfcs/0012-thin-harnesses.md) (pi and OpenCode), [How the edge works](edge.md)

`aw-tool` is a small command, in every Agent Workspace sandbox image, that lets an agent
call its application's own tools from the shell. Each tool service is an MCP server, and
`aw-tool` is an MCP client for harnesses that do not speak MCP themselves, such as pi. It
works in any harness that can run a command. Everything shown here is built and was checked
in the Docker sandbox on 2026-10-05.

## 1. The picture

```text
 SANDBOX                                   THE OWNER'S MACHINE
 ───────                                   ───────────────────

 agent runs:                               GATEWAY (aw)                      THE APPLICATION
 aw-tool company greet '{"name":"Ada"}'    ────────────                      ───────────────
        │                                  session token ok?
        │  MCP: initialize, tools/call     clock not run out?
        │  POST /tools/company/mcp         service "company" in the manifest?
        │  Authorization: <session token>  │
        ▼                                  │
     EDGE ───────────────────────────────► │  forwards to <url>/mcp, with
     (forwards /v1/ and /tools/)           │    Authorization: Bearer <service token>   ──► MCP server
                                           │    X-Agent-Workspace-Session: <session ID>      checks the token,
                                           │  records tool.request (no body)                 runs the tool
        ◄──────────────────────────────────┴────────────────────────────────────────────────  {"greeting": ...}
 prints:
 { "greeting": "Hello, Ada" }
```

Claude Code and OpenCode take the same path with their own MCP clients; Agent Workspace
configures them for every tool service. pi takes it with `aw-tool`.

Three things to take from it:

- **`aw-tool` decides nothing.** It turns a command line into an MCP call and prints the
  answer. What a tool does is the application's service's business. Whether this agent may
  use it is the service's too, unless the session file names the tools it may call. Then the
  gateway refuses the others.
- **No secret is in the sandbox.** `aw-tool` uses the session token the harness already
  holds, which works only at this session's gateway. The token that unlocks the
  application's service is added by the gateway, outside.
- **Every request is in the session's record,** as `tool.request`, with no arguments or
  results in it.

## 2. Using it

```sh
aw-tool                                   # the tool services this session may call
aw-tool <service>                         # that service's tools
aw-tool <service> <tool> ['<JSON>']       # call a tool, with JSON arguments
aw-tool <service> <tool> -                # the same, reading the JSON from stdin
```

Real output, against `examples/tool-service`, which offers `time_now` and `greet`:

```text
$ aw-tool
{
  "services": [
    "company"
  ]
}

$ aw-tool company
{
  "tools": [
    {
      "name": "greet",
      "description": "Greets someone.",
      "input_schema": {
        "additionalProperties": false,
        "properties": {
          "name": {
            "description": "who to greet",
            "type": "string"
          }
        },
        "required": [
          "name"
        ],
        "type": "object"
      }
    },
    {
      "name": "time_now",
      "description": "The current time, in UTC.",
      "input_schema": {
        "additionalProperties": false,
        "type": "object"
      }
    }
  ]
}

$ aw-tool company time_now
{
  "now": "2026-10-05T22:27:01Z"
}

$ aw-tool company greet '{"name": "Ada"}'
{
  "greeting": "Hello, Ada"
}
```

When something is refused or wrong, it says so on stderr and exits non-zero:

| You run | It prints | Exit |
|---|---|---|
| a tool the service does not have, or does not offer this agent | `aw-tool: unknown tool "delete_everything"` | 2 |
| arguments that do not fit the tool's schema | `aw-tool: validating "arguments": validating root: required: missing properties: ["name"]` | 2 |
| arguments that are not JSON | `aw-tool: arguments must be a JSON object: invalid character 'a' in literal null (expecting 'u')` | 1 |
| a service not in this session | `aw-tool: no tool service "other" in this session (have: company)` | 1 |
| a call the service will not let in | `aw-tool: connecting to "company": calling "initialize": sending "initialize": Unauthorized` | 1 |
| it outside a session | `aw-tool: this is not an Agent Workspace session (ANTHROPIC_BASE_URL and ANTHROPIC_API_KEY are not set)` | 1 |

Exit 2 means the service answered with an error; exit 1 means the call never got that far.
A tool that returns an error of its own also exits 2, with the tool's message.

## 3. One call, step by step

```text
 1. aw-tool reads its environment, set by Agent Workspace when the session starts:
      ANTHROPIC_BASE_URL   the gateway, as the sandbox sees it   http://edge:8080
      ANTHROPIC_API_KEY    the session token                     aw-sess-…
      AW_TOOLS             the services in this session          company
 2. It checks the service is in AW_TOOLS and the arguments are a JSON object.
 3. It connects to   http://edge:8080/tools/company/mcp   with
               Authorization: Bearer aw-sess-…
    and sends MCP's initialize, then one tools/call (or tools/list):
               {"jsonrpc":"2.0","method":"tools/call","params":{"name":"greet","arguments":{"name":"Ada"}},…}
 4. The edge passes /tools/ to the gateway, adding its edge secret.
 5. For each request, the gateway checks the edge secret, the session token and the clock,
    finds "company" in the manifest, and forwards to   <service url>/mcp   with
               Authorization: Bearer <service token>
               X-Agent-Workspace-Session: <session ID>
    removing the session token and the edge secret.
 6. The service checks its token, validates the arguments against the tool's schema, runs
    the tool and answers {"structuredContent": {"greeting": "Hello, Ada"}, …}.
 7. The gateway records each request as
               tool.request {service, method, path, status, bytes_in, bytes_out}
    with no arguments or results in it: two per aw-tool command.
 8. aw-tool prints the structured result, or the text content when there is none.
```

The session's model budget does not apply to tool calls; its clock does. After the session
expires, `aw-tool` gets `403 session expired`.

## 4. How it is implemented

| Part | Where | What it does |
|---|---|---|
| `aw-tool` | `cmd/aw-tool` | About 180 lines of Go on the official MCP Go SDK: reads the environment, connects, makes one call, prints JSON |
| The images | `Makefile`, `images/{claude-code,opencode,pi,kodelet,goose,codex}/Dockerfile` | `make image` builds `aw-tool` as a static Linux binary into `images/shared/aw-tool` (not in git), and each image copies it to `/usr/local/bin` |
| `AW_TOOLS` | `internal/session/harness.go`, `harnessEnv` | The names of the manifest's tool services, set for every harness |
| Claude Code and OpenCode | `claudeMCPConfig` in `internal/session/claudecode.go`, `openCodeMCP` in `internal/session/opencode.go` | An MCP server per tool service, with the address and token filled in from the environment |
| The route | `internal/edge/edge.go` | The edge forwards `/tools/` to the gateway, as it does `/v1/` |
| The forwarding | `internal/gateway/gateway.go`, `serveTool` | Checks, forwards with the service token and session ID, records `tool.request` |
| The tools allowed | `internal/gateway/toollimit.go` | Refuses a service's other tools, and cuts them from its list |
| The manifest | `internal/manifest/manifest.go`, `ToolService` | `tools.services`: name, URL, token, and the tools allowed |

Tests: `cmd/aw-tool` (every command and error, against a real MCP server, and the header it
sends), `internal/gateway` (tokens, session ID, record, unknown service, expiry, a spent
budget not blocking tools), `internal/session` (what each harness is given), and
`internal/controlplane` (`TestToolServiceThroughTheGateway`: a harness in a real session
runs the real `aw-tool` binary through a live gateway to an MCP server).

## 5. Giving an agent tools: the manifest

```yaml
tools:
  services:
    - name: company                          # a-z, 0-9 and '-'; the name the agent types
      url: http://127.0.0.1:7070/tools       # on the owner's side; MCP at <url>/mcp
      token: 9f2c…                           # make one per session; never shown to the agent
      tools: [greet]                         # optional: the only tools the agent may call
```

The token is how the service knows a call came through this session's gateway. Make a new
one per session, keep it (or its hash) so the service can check it, and stop accepting it
when the session ends. An `mcp: true` line, from RFC 0013, is still accepted and ignored.

## 6. Writing a tool service

A tool service is an MCP server at `<url>/mcp`, speaking streamable HTTP, written with any
MCP SDK. It should:

- check `Authorization: Bearer <token>` against the token it put in the manifest;
- run stateless, since each `aw-tool` command is a new connection;
- read `X-Agent-Workspace-Session` if it wants to know which session is calling.

`examples/tool-service/main.go` is a complete one, on the official Go SDK:

```go
server := mcp.NewServer(&mcp.Implementation{Name: "company", Version: "1"}, nil)
mcp.AddTool(server, &mcp.Tool{Name: "greet", Description: "Greets someone."},
	func(_ context.Context, req *mcp.CallToolRequest, in greetIn) (*mcp.CallToolResult, greetOut, error) {
		// The session calling, from the gateway, if the tool wants it.
		log.Printf("greet from session %s", req.Extra.Header.Get("X-Agent-Workspace-Session"))
		return nil, greetOut{"Hello, " + in.Name}, nil
	})

mcpHandler := mcp.NewStreamableHTTPHandler(
	func(*http.Request) *mcp.Server { return server },
	&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
)
// Only this session's gateway has the token.
http.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
		http.Error(w, "not this session's gateway", http.StatusUnauthorized)
		return
	}
	mcpHandler.ServeHTTP(w, r)
}))
```

The SDK infers each tool's input schema from its Go type (`greetIn`), validates arguments
against it before the handler runs, and returns the output type as structured content. The
SDKs for other languages work the same way.

To offer different agents different tools, build the server per request (the function
passed to `NewStreamableHTTPHandler` receives the request) and add only the tools that
caller may use; anything else is an unknown tool to it.

## 7. Try it yourself

With Ollama serving `qwen2.5:7b`:

```sh
make build image
TOOL_TOKEN=9f2c-demo-token go run ./examples/tool-service &
```

```yaml
# tools.yaml
version: 1
name: tools-demo
duration: 5m
agent:
  harnesses: [pi]
  model: qwen2.5:7b
  permissions: {mode: full}
tools:
  services:
    - {name: company, url: "http://127.0.0.1:7199", token: "9f2c-demo-token"}
```

```sh
AW_UPSTREAM_API_KEY=ollama ./bin/aw run -f tools.yaml --upstream http://127.0.0.1:11434 \
  --prompt "Run this exact shell command: aw-tool company time_now  Then reply with only the time it gives."

./bin/aw events <ID> | grep tool.request
```

On 2026-10-05 this ran in the Docker sandbox with egress denied: pi ran the command, the
agent replied `22:26:17`, the time the service returned, and the record held:

```text
gateway  tool.request  {"service": "company", "method": "POST", "path": "/mcp", "status": 200,
                        "bytes_in": 273, "bytes_out": 317}
gateway  tool.request  {"service": "company", "method": "POST", "path": "/mcp", "status": 200,
                        "bytes_in": 303, "bytes_out": 262}
```

Asked to call `greet` with JSON arguments, the same 7B model fumbled the shell quoting and
never ran the command. Larger models do not; reading the arguments from stdin
(`aw-tool company greet -`) is an easier form for small ones.

## 8. What it does not do

- **One call per command.** No kept MCP session, streaming, notifications or batches.
- **Tools only.** No MCP resources or prompts.
- **JSON arguments only.** No `key=value` forms; quote the JSON for the shell, or use `-`.
- **No retries.** A failed call fails; the agent decides what to do.
- **No limits of its own.** Any rate or spending limits are the service's to apply; tool
  calls do not count against the session's model budget.
- **It does not hide the arguments from the agent's own output.** Whatever the agent passes
  or receives is in the harness's output like any command; only the session record leaves
  them out.
