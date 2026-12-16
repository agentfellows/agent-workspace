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

## What it is for

- **Giving someone an agent:** a teammate, a student or a contractor gets an agent with a budget and a deadline, without your API key.
- **Running agents on tasks unattended:** a prompt in, a result and an exit code out, in a sandbox that can only reach what the task needs.
- **Building on it:** `aw serve` is an HTTP API with Go and Rust SDKs, for an application that runs sessions for its users. [AgentFellows](https://github.com/agentfellows/agentfellows) runs its agents on it.

Every limit is enforced outside the agent: the agent cannot turn it off ([ADR 0004](docs/decisions/0004-enforce-boundaries-outside-the-harness.md)).

| Limit | How |
|---|---|
| Model key | The gateway adds it to each call. The sandbox holds a session token, which works only through the gateway and only for this session. |
| Budget | Each reply is priced as it arrives. A call over the budget is refused, and the session ends as `budget_exhausted`. |
| Time | The session ends when its time is up. |
| Network | The sandbox has no route out. Its edge lets through the model calls and the hosts in `network.allow`. |
| Files | The agent sees only its workspace, and the inputs and skills given to it, read-only. |
| Models | With `agent.model` set, the gateway refuses any other model. |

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

Without `--prompt`, the agent opens in your terminal. `bin/aw watch ID`, in a second terminal, shows a session's time, spend and events as they happen.

```sh
bin/aw sessions          # every session, with its outcome and cost
bin/aw events ID         # a session's record, as JSON lines
bin/aw workspaces        # workspaces kept between sessions
bin/aw prices            # the price table in effect
```

A session's files are in `~/.agent-workspace/sessions/ID/`. `AW_HOME` moves that folder.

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
| `tools` | MCP servers of your application that the agent may call |

## Agents and sandboxes

| Harness | Agent |
|---|---|
| `claude-code` | [Claude Code](https://www.anthropic.com/claude-code) |
| `opencode` | [OpenCode](https://opencode.ai) |
| `pi` | [pi](https://github.com/badlogic/pi-mono) |
| `kodelet` | [Kodelet](https://github.com/jingkaihe/kodelet) |
| `goose` | [goose](https://github.com/block/goose): speaks MCP itself, so the session's tool services are tools of its own. Headless only |
| `talk` | No agent program and no sandbox: `aw` holds the conversation itself, for an agent that only talks and calls tools. Through `aw serve` only. |

| `--sandbox` | Where the agent runs |
|---|---|
| `docker` | A container per session, the default. On Linux, `aw serve --docker-runtime kata` or `runsc` gives each one a kernel of its own: see [sandbox runtimes](docs/sandbox-runtimes.md) |
| `apple` | An Apple container per session, each a small virtual machine. macOS 26 on Apple silicon |
| `none` | Your own machine, with no isolation. For trying things out |

## For applications

`aw serve` runs sessions for an application over HTTP, on `127.0.0.1:7171`: create a session, follow its events, read its output and revoke it. The SDKs are in [`sdk/go`](sdk/go) and [`sdk/rust`](sdk/rust). [How the service API works](docs/service-api.md) has the requests and answers.

To reach it from another machine, serve it over HTTPS with a certificate: `aw serve --addr 0.0.0.0:7171 --tls-cert cert.pem --tls-key key.pem`. Without one it listens on loopback only. See [serving over TLS](docs/service-api.md#serving-over-tls).

## Documentation

- [Architecture](docs/architecture.md): the parts, the boundaries and what each trusts
- [How a headless session works](docs/headless-sessions.md) and [how a sandbox reaches the network](docs/edge.md)
- [Pricing](docs/pricing.md): how a reply becomes dollars, and pricing a model yourself
- [Decisions](docs/decisions/), [RFCs](docs/rfcs/) and [milestones](docs/milestones/)

## Repository layout

```text
cmd/aw/            the aw command
cmd/aw-tool/       the command agents use to call their application's tools
internal/
  manifest/        the session file
  session/         a session from start to end
  sandbox/         Docker, Apple containers and none
  edge/            the sandbox's only way out
  gateway/         the model proxy: key, metering, budget
  ledger/          the record of each session
  controlplane/    aw serve
  workspace/       workspaces kept between sessions
  tui/             aw watch
images/            a sandbox image per agent, and the edge's
sdk/               the Go and Rust SDKs
examples/          session files, and a tool service
docs/              how it works, decisions, RFCs, milestones
```

## Status

Early: it runs, and is tested with real agents on macOS and Linux, but the API and the session file may change before 1.0. Sessions run on one machine; joining a session from elsewhere is [planned](docs/milestones/m1-delegation.md). On Linux, run `aw` as an ordinary user: as root, the sandbox cannot write to its workspace.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report a vulnerability privately, as [SECURITY.md](SECURITY.md) says.

## License

[Apache License 2.0](LICENSE).
