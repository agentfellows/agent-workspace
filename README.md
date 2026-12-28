# Agent Workspace

Agent Workspace runs an AI coding agent, such as Claude Code, OpenCode, pi, Kodelet or goose, in a sandbox of its own. You set how long the agent may run, what it may spend, which hosts it may reach and which model it may use. Your model key never enters the sandbox: a gateway outside it adds the key to each call and stops the session when the budget or the time runs out. Every step is recorded, so you can read back what the agent did and what it cost.

Run a session from the terminal with `aw`, or from an application through `aw serve`, an HTTP API with Go and Rust SDKs.

```text
 you or your application ──► aw ──► sandbox: the agent and its workspace
                              │
                              ├── gateway: holds your model key, meters every call, enforces the budget and the clock
                              ├── edge:    the sandbox's only way out, to the hosts you allow
                              └── ledger:  every step, to read back or replay
```

The words used throughout:

| Word | What it means here |
|---|---|
| **Session** | One run of an agent, from start to end, with its own limits and record |
| **Session file** | The YAML file that sets a session's limits. The docs also call it the manifest |
| **Harness** | The agent program that runs in the sandbox, such as Claude Code |
| **Sandbox** | The container the agent runs in |
| **Gateway** | The part of `aw` that every model call passes through |
| **Edge** | A small proxy beside the sandbox that every network connection passes through |
| **Ledger** | The record of every session, a SQLite database on your machine |

## What it is for

- **Giving someone an agent:** a teammate, a student or a contractor gets an agent with a budget and a deadline, without your API key.
- **Running agents on tasks unattended:** a prompt in, a result and an exit code out, in a sandbox that can only reach what the task needs.
- **Building on it:** `aw serve` is an HTTP API with Go and Rust SDKs, for an application that runs sessions for its users. [AgentFellows](https://github.com/agentfellows/agentfellows) runs its agents on it.

These limits are enforced outside the agent, so the agent cannot turn them off ([ADR 0004](docs/decisions/0004-enforce-boundaries-outside-the-harness.md)):

| Limit | How |
|---|---|
| Model key | The gateway adds it to each call. The sandbox holds a session token, which works only through the gateway and only for this session. |
| Budget | Each reply is priced as it arrives. A call over the budget is refused, and the session ends as `budget_exhausted`. |
| Time | The session ends when its time is up. |
| Network | The sandbox has no route out. Its edge lets through the model calls and the hosts in `network.allow`. |
| Files | The agent sees only its workspace, and the inputs and skills given to it, read-only. |
| Models | With `agent.model` set, the gateway refuses any other model. |

The network and file limits need a real sandbox: `--sandbox none` has neither. `aw` warns about a limit it knows it cannot enforce, and records it as a `policy.unenforced` event.

## Install

You need:

- [Go](https://go.dev/dl/) 1.26 or later, `make` and `git`.
- [Docker](https://docs.docker.com/get-started/get-docker/), running. On a Mac with Apple silicon and macOS 26, Apple's `container` tool works in its place.
- A model: an Anthropic API key, or a service with Anthropic's Messages API, such as [Ollama](https://ollama.com).

```sh
git clone https://github.com/agentfellows/agent-workspace
cd agent-workspace
make build    # bin/aw
make image    # the sandbox images, for Docker
```

`make image` builds an image for each agent: Claude Code, OpenCode, pi, Kodelet and goose. For Apple's containers, run `make image-apple` instead.

## Run a session

With an Anthropic key:

```sh
export AW_UPSTREAM_API_KEY=sk-ant-...
bin/aw run -f examples/manifests/headless.yaml --prompt "List the files here and describe them"
```

With a local model, through Ollama:

```sh
ollama pull qwen2.5:7b
export AW_UPSTREAM_API_KEY=ollama    # Ollama ignores the key, but aw needs one
mkdir -p ~/.agent-workspace
cat >> ~/.agent-workspace/prices.toml <<'EOF'
[[model]]
prefix = "qwen2.5"
input = 0
output = 0
EOF
bin/aw run -f examples/manifests/local.yaml --upstream http://127.0.0.1:11434 \
  --prompt "Write hello.js, run it with node and show what it printed"
```

The price row makes the local model free. Without it, a model missing from the table is charged at the highest price in it.

The agent's answer goes to stdout, and `aw`'s own lines to stderr. The local model above gave:

```text
aw: session TB7RVK2M9QXDH4WE created  (watch: aw watch TB7RVK2M9QXDH4WE)
← Write hello.js
Wrote file successfully.
$ node /workspace/hello.js
Hello, World!
The script printed: Hello, World!
aw: session TB7RV completed: 3 requests, 7099 tokens, $0.0000
```

`TB7RV` is the session's ID. The commands below take it.

Without `--prompt`, the agent opens in your terminal. `bin/aw watch ID`, in a second terminal, shows a session's time, spend and events as they happen.

```sh
bin/aw sessions          # every session, with its outcome and cost
bin/aw events ID         # a session's record, as JSON lines
bin/aw workspaces        # workspaces kept between sessions
bin/aw prices            # the price table in effect
```

A session's files are in `~/.agent-workspace/sessions/ID/`.

### Exit codes

`aw run` says how the session ended, so a script need not read the record:

| Code | What happened |
|---|---|
| 0 | The agent finished |
| 1 | The session could not be run |
| 2 | The command or a flag was not recognised |
| 10 | The agent exited with an error |
| 11 | The budget stopped it |
| 12 | The time ran out |
| 130 | You interrupted it |

### Environment variables

| Variable | What it sets |
|---|---|
| `AW_UPSTREAM_API_KEY` | Your model key. Without it, `ANTHROPIC_API_KEY` is used |
| `AW_HOME` | Where `aw` keeps its state. Default `~/.agent-workspace` |
| `AW_PRICES` | Your price file. Default `$AW_HOME/prices.toml` |
| `AW_API_KEY` | The key callers of `aw serve` must send. By default one is created in `$AW_HOME/api-key` |
| `AW_DOCKER_RUNTIME` | The Docker runtime `aw serve` uses. The same as `--docker-runtime` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | An OpenTelemetry collector to send telemetry to, such as `http://127.0.0.1:4318`. Without it nothing is sent. [What is sent](docs/rfcs/0007-telemetry.md) |

## A session file

```yaml
version: 1
name: debug-checkout-service
duration: 75m
workspace:
  repository: https://github.com/acme/checkout-service
  commit: 918af23
  setup: ["npm ci"]
agent:
  harnesses: [claude-code]
budget:
  tokens: 250000
  cost_usd: 5.00
network:
  egress: deny
  allow: [registry.npmjs.org]
```

[RFC 0001](docs/rfcs/0001-session-manifest.md) describes every field. `bin/aw manifest validate FILE` checks a file.

| Field | What it sets |
|---|---|
| `workspace` | A repository and commit to start from, setup commands, and `name` to keep the files for the next session |
| `agent` | The harnesses allowed, the model, its effort and its permissions |
| `budget` | Tokens and dollars for the whole session |
| `network` | `deny` with an allow list, or `allow` |
| `tools` | Your application's own tools, served over MCP (a standard way to offer tools to an agent), that the agent may call |

## Agents and sandboxes

| Harness | Agent |
|---|---|
| `claude-code` | [Claude Code](https://www.anthropic.com/claude-code) |
| `opencode` | [OpenCode](https://opencode.ai) |
| `pi` | [pi](https://github.com/badlogic/pi-mono) |
| `kodelet` | [Kodelet](https://github.com/jingkaihe/kodelet) |
| `goose` | [goose](https://github.com/block/goose). Needs a prompt: it cannot open in your terminal |
| `talk` | No agent program and no sandbox: `aw` holds the conversation itself, for an agent that only talks and calls tools. Through `aw serve` only |

All but Claude Code need `agent.model` in the session file.

| `--sandbox` | Where the agent runs |
|---|---|
| `docker` | A container per session, the default. On Linux, `aw serve --docker-runtime kata` or `runsc` gives each one a kernel of its own: see [sandbox runtimes](docs/sandbox-runtimes.md) |
| `apple` | An Apple container per session, each a small virtual machine. macOS 26 on Apple silicon |
| `lambda` | An AWS Lambda MicroVM per session, through `aw serve` only. New: see [sandboxes on AWS](docs/aws-lambda.md) |
| `none` | Your own machine, with no isolation. For trying things out |

## For applications

`aw serve` runs sessions for an application over HTTP, on `127.0.0.1:7171`: create a session, follow its events, read its output and revoke it. Start it in one terminal:

```sh
bin/aw serve
```

Then, in another, with [`jq`](https://jqlang.org) to build the request:

```sh
KEY=$(cat ~/.agent-workspace/api-key)    # created when aw serve first starts
API=http://127.0.0.1:7171/v1

# Start a session. The answer comes at once, with the session's ID.
ID=$(jq -n --rawfile manifest examples/manifests/headless.yaml \
       --arg prompt "List the files here and describe them" '{$manifest, $prompt}' |
     curl -s -H "Authorization: Bearer $KEY" -d @- $API/sessions | jq -r .id)

# Follow it until it ends, then read what the agent printed.
curl -sN -H "Authorization: Bearer $KEY" "$API/sessions/$ID/events?follow=1"
curl -s -H "Authorization: Bearer $KEY" $API/sessions/$ID/output
```

The SDKs in [`sdk/go`](sdk/go) and [`sdk/rust`](sdk/rust) do the same from code. [How the service API works](docs/service-api.md) has every request and answer.

To reach it from another machine, serve it over HTTPS with a certificate: `aw serve --addr 0.0.0.0:7171 --tls-cert cert.pem --tls-key key.pem`. Without one it listens on loopback only. See [serving over TLS](docs/service-api.md#serving-over-tls), or [running on one cloud server](docs/cloud-server.md) for the whole setup, step by step.

## Let someone else use a session

A session can be shared: you send a link, and someone uses the agent from their browser under your budget and rules, while you watch their terminal live. It is off unless the session file has `sharing: {join: true}`. [Sharing a session](docs/sharing-a-session.md) shows how, and how to put the terminal in your own page.

## When something goes wrong

| You see | What to do |
|---|---|
| `set AW_UPSTREAM_API_KEY ...` | Export your model key in the terminal that runs `aw` |
| `Unable to find image 'agent-workspace/...'`, or `the edge image ... is missing` | Run `make image`, or `make image-apple` for Apple's containers |
| `harness "..." needs agent.model` | Set `agent.model` in the session file |
| `warning: not enforced by this sandbox: [...]` | The session runs, but nothing holds the agent to the limits listed. `--sandbox none` is the usual cause |
| The agent cannot download a package | Look for `network.blocked` in `bin/aw events ID`, and add its host to `network.allow` |
| The agent says it failed to log in | Check the last line `aw` printed. An agent often reports a used-up budget this way |
| A container named `aw-ID` is left running | `aw` was killed before it could clean up: see [workspace lifecycle](docs/workspace-lifecycle.md) |

## Documentation

- [Architecture](docs/architecture.md): the parts, the boundaries and what each trusts
- [How a headless session works](docs/headless-sessions.md) and [how a sandbox reaches the network](docs/edge.md)
- [Sharing a session](docs/sharing-a-session.md) with someone in a browser
- [Running on one cloud server](docs/cloud-server.md)
- [Sandboxes on AWS, one virtual machine a session](docs/aws-lambda.md)
- [Pricing](docs/pricing.md): how a reply becomes dollars, and pricing a model yourself
- [Decisions](docs/decisions/), [RFCs](docs/rfcs/) and [milestones](docs/milestones/)

## Repository layout

```text
cmd/aw/            the aw command
cmd/aw-tool/       the command agents use to call their application's tools
cmd/aw-shim/       holds a shared session's terminal inside its sandbox
internal/
  manifest/        reads and checks the session file
  session/         a session from start to end
  sandbox/         Docker, Apple containers and none
  edge/            the sandbox's only way out
  gateway/         the model proxy: key, metering, budget
  upstream/        the model providers aw serve may use
  ledger/          the record of each session
  relay/           a shared session's pages: who may type, who may watch
  shim/            the terminal held by aw-shim
  replay/          works out a session's state from its record
  controlplane/    aw serve
  workspace/       workspaces kept between sessions
  tui/             aw watch
images/            a sandbox image per agent, and the edge's
sdk/               the Go and Rust SDKs, and the browser terminal
examples/          session files, and a tool service
docs/              how it works, decisions, RFCs, milestones
```

## Status

Early: it runs, and is tested with real agents on macOS and Linux, but the API and the session file may change before 1.0. Sessions run on one machine; shared sessions go on through a restart of `aw serve`, and the others end with it. On Linux, run `aw` as an ordinary user: as root, the sandbox cannot write to its workspace.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report a vulnerability privately, as [SECURITY.md](SECURITY.md) says.

## License

[Apache License 2.0](LICENSE).
