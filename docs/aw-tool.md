# How aw-tool works

Status: living document · Last updated: 2026-10-06
Related: [RFC 0013](rfcs/0013-tool-services.md) (tool services, the design), [RFC 0012](rfcs/0012-thin-harnesses.md) (pi and OpenCode), [How the edge works](edge.md)

`aw-tool` is a small command, in every Agent Workspace sandbox image, that lets an agent
call its application's own tools from the shell. It exists for harnesses that do not
speak MCP, such as pi, and works in any harness that can run a command. Everything shown
here is built and was checked in the Docker sandbox on 2026-10-05.

## 1. The picture

```text
 SANDBOX                                   THE OWNER'S MACHINE
 ───────                                   ───────────────────

 agent runs:                               GATEWAY (aw)                      THE APPLICATION
 aw-tool company greet '{"name":"Ada"}'    ────────────                      ───────────────
        │                                  session token ok?
        │  POST /tools/company/call        clock not run out?
        │  Authorization: <session token>  service "company" in the manifest?
        ▼                                  │
     EDGE ───────────────────────────────► │  forwards to the service's URL, with
     (forwards /v1/ and /tools/)           │    Authorization: Bearer <service token>   ──► tool service
                                           │    X-Agent-Workspace-Session: <session ID>      checks the token,
                                           │  records tool.request (no body)                 decides, answers
        ◄──────────────────────────────────┴────────────────────────────────────────────────  {"result": ...}
 prints:
 { "greeting": "Hello, Ada" }
```

Three things to take from it:

- **`aw-tool` decides nothing.** It turns a command line into an HTTP call and prints the
  answer. What a tool does, and whether this agent may use it, is the application's
  service's business.
- **No secret is in the sandbox.** `aw-tool` uses the session token the harness already
  holds, which works only at this session's gateway. The token that unlocks the
  application's service is added by the gateway, outside.
- **Every call is in the session's record,** as `tool.request`, with no arguments or
  results in it.

## 2. Using it

```sh
aw-tool                                   # the tool services this session may call
aw-tool <service>                         # that service's tools
aw-tool <service> <tool> ['<JSON>']       # call a tool, with JSON arguments
```

Real output, against a service offering `time_now` and `greet`:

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
      "name": "time_now",
      "description": "The current time, in UTC.",
      "input_schema": { "type": "object", "properties": {} }
    },
    {
      "name": "greet",
      "description": "Greets someone.",
      "input_schema": { "type": "object", "properties": { "name": { "type": "string" } }, "required": ["name"] }
    }
  ]
}

$ aw-tool company time_now
{
  "now": "2026-10-06T09:00:00Z"
}

$ aw-tool company greet '{"name": "Ada"}'
{
  "greeting": "Hello, Ada"
}
```

When something is refused or wrong, it says so on stderr and exits non-zero:

| You run | It prints | Exit |
|---|---|---|
| a tool the service refuses | `aw-tool: this agent may not use that tool: delete_everything` | 2 |
| a tool the service does not have | `aw-tool: no such tool: "no_such_tool"` | 2 |
| arguments that are not JSON | `aw-tool: arguments must be JSON: Unexpected token 'a', "name=Ada" is not valid JSON` | 1 |
| a service not in this session | `aw-tool: no tool service "other" in this session (have: company)` | 1 |
| it outside a session | `aw-tool: this is not an Agent Workspace session (ANTHROPIC_BASE_URL and ANTHROPIC_API_KEY are not set)` | 1 |

Exit 2 means the service answered with an error; exit 1 means the call never reached it.
Messages after `aw-tool:` on exit 2 are the service's own.

## 3. One call, step by step

```text
 1. aw-tool reads its environment, set by Agent Workspace when the session starts:
      ANTHROPIC_BASE_URL   the gateway, as the sandbox sees it   http://edge:8080
      ANTHROPIC_API_KEY    the session token                     aw-sess-…
      AW_TOOLS             the services in this session          company
 2. It checks the service is in AW_TOOLS and the arguments are JSON.
 3. It sends   POST http://edge:8080/tools/company/call
               Authorization: Bearer aw-sess-…
               {"tool": "greet", "arguments": {"name": "Ada"}}
 4. The edge passes /tools/ to the gateway, adding its edge secret.
 5. The gateway checks the edge secret, the session token and the clock, finds "company"
    in the manifest, and forwards to   <service url>/call   with
               Authorization: Bearer <service token>
               X-Agent-Workspace-Session: <session ID>
    removing the session token and the edge secret.
 6. The service answers {"result": {"greeting": "Hello, Ada"}}.
 7. The gateway records   tool.request {service, method, path, status, bytes_in, bytes_out}
                         with no arguments or results in it
 8. aw-tool prints the result.
```

The session's model budget does not apply to tool calls; its clock does. After the session
expires, `aw-tool` gets `403 session expired`.

## 4. How it is implemented

| Part | Where | What it does |
|---|---|---|
| `aw-tool` | `images/shared/aw-tool` | About 60 lines of Node.js (every image is `node:22-slim`), no dependencies: reads the environment, makes one `fetch`, prints JSON |
| The images | `images/{claude-code,opencode,pi}/Dockerfile` | `COPY shared/aw-tool /usr/local/bin/aw-tool`. `make image` builds them with `images/` as the context, so they can share the file |
| `AW_TOOLS` | `internal/session/harness.go`, `harnessEnv` | The names of the manifest's tool services, set for every harness |
| The route | `internal/edge/edge.go` | The edge forwards `/tools/` to the gateway, as it does `/v1/` |
| The forwarding | `internal/gateway/gateway.go`, `serveTool` | Checks, forwards with the service token and session ID, records `tool.request` |
| The manifest | `internal/manifest/manifest.go`, `ToolService` | `tools.services`: name, URL, token, and whether it also speaks MCP |

Tests: `internal/gateway` (tokens, session ID, record, unknown service, expiry, a spent
budget not blocking tools), `internal/session` (what each harness is given), and
`internal/controlplane` (`TestToolServiceThroughTheGateway`: a harness in a real session
runs the real `aw-tool` script through a live gateway).

## 5. Giving an agent tools: the manifest

```yaml
tools:
  services:
    - name: company                          # a-z, 0-9 and '-'; the name the agent types
      url: http://127.0.0.1:7070/tools       # on the owner's side; only the gateway calls it
      token: 9f2c…                           # make one per session; never shown to the agent
      mcp: true                              # optional: it also speaks MCP at <url>/mcp
```

The token is how the service knows a call came through this session's gateway. Make a new
one per session, keep it (or its hash) so the service can check it, and stop accepting it
when the session ends.

## 6. Writing a tool service

A service answers two calls, at any URL the gateway can reach:

| Call | Body | Answer |
|---|---|---|
| `GET <url>/tools` | none | `{"tools": [{"name", "description", "input_schema"}]}` |
| `POST <url>/call` | `{"tool": "<name>", "arguments": {...}}` | `{"result": <anything JSON>}`; or an error status with `{"error": {"code": "...", "message": "..."}}` |

On every call it should check `Authorization: Bearer <token>` against the token it put in
the manifest, and may use `X-Agent-Workspace-Session` to know which session is calling.

A complete one in Python, standard library only:

```python
import json, http.server

TOKEN = "9f2c..."   # the token you put in the manifest
TOOLS = [{"name": "time_now", "description": "The current time, in UTC.",
          "input_schema": {"type": "object", "properties": {}}}]

class Service(http.server.BaseHTTPRequestHandler):
    def answer(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(data)

    def allowed(self):
        if self.headers.get("Authorization") != "Bearer " + TOKEN:
            self.answer(401, {"error": {"code": "unauthorized", "message": "not this session's gateway"}})
            return False
        return True

    def do_GET(self):                       # GET /tools
        if self.allowed():
            self.answer(200, {"tools": TOOLS})

    def do_POST(self):                      # POST /call
        if not self.allowed():
            return
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if req["tool"] == "time_now":
            self.answer(200, {"result": {"now": "2026-10-06T09:00:00Z"}})
        else:
            self.answer(404, {"error": {"code": "unknown_tool", "message": "no such tool: " + req["tool"]}})

http.server.HTTPServer(("127.0.0.1", 7199), Service).serve_forever()
```

## 7. Try it yourself

With the service above running on port 7199 and Ollama serving `qwen2.5:7b`:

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
    - {name: company, url: "http://127.0.0.1:7199", token: "9f2c..."}
```

```sh
make build image
AW_UPSTREAM_API_KEY=ollama ./bin/aw run -f tools.yaml --upstream http://127.0.0.1:11434 \
  --prompt "Run this exact shell command: aw-tool company time_now  Then reply with only the time it gives."

./bin/aw events <ID> | grep tool.request
```

On 2026-10-05 the same setup, with a service returning a secret word, ran in the Docker
sandbox with egress denied: pi ran the command, the service received its own token and the
session's ID, the agent replied with the word, and the record held:

```text
gateway  tool.request  {"service": "company", "method": "POST", "path": "/call", "status": 200,
                        "bytes_in": 34, "bytes_out": 71}
```

## 8. aw-tool or MCP

| | `aw-tool` | MCP |
|---|---|---|
| Harnesses | Any with a shell: pi, Claude Code, OpenCode | Those that speak MCP: Claude Code, OpenCode |
| How the agent finds the tools | Runs `aw-tool <service>`, or the prompt says | The harness lists them itself |
| Service side | Two plain HTTP calls | An MCP server at `<url>/mcp` |
| Path out of the sandbox | The same: edge, gateway, service token added outside | The same |

A service can offer both, and set `mcp: true`. Then Claude Code and OpenCode use MCP, and pi
uses `aw-tool`, against the same tools.

## 9. What it does not do

- **One call per command.** No sessions, streaming or batches.
- **JSON arguments only.** No `key=value` forms; quote the JSON for the shell.
- **No retries.** A failed call fails; the agent decides what to do.
- **No limits of its own.** Any rate or spending limits are the service's to apply; tool
  calls do not count against the session's model budget.
- **It needs Node.js in the image.** Every Agent Workspace image has it; a custom image
  must too, or ship its own client for the same two calls.
- **It does not hide the arguments from the agent's own output.** Whatever the agent passes
  or receives is in the harness's output like any command; only the session record leaves
  them out.
