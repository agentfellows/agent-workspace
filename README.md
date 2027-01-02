# Agent Workspace

Agent Workspace runs an AI coding agent, such as OpenCode, Claude Code, Codex, pi or goose, in a sandbox of its own. You set how long the agent may run, what it may spend, which hosts it may reach and which model it may use. Your model key never enters the sandbox: a gateway outside it adds the key to each call and stops the session when the budget or the time runs out. Every step is recorded, so you can read back what the agent did and what it cost.

It starts on your laptop with one command. The same session files then run on a server, or on many machines at once.

```text
 you or your application ──► aw ──► sandbox: the agent and its workspace
                              │
                              ├── gateway: holds your model key, meters every call, enforces the budget and the clock
                              ├── edge:    the sandbox's only way out, to the hosts you allow
                              └── ledger:  every step, to read back or replay
```

## What it gives you

| You want to | It gives you |
|---|---|
| Let an agent work on a task alone | `aw run --prompt`: a prompt in, a result and an exit code out, in a sandbox that reaches only what the task needs |
| Give someone an agent without your API key: a teammate, a student, a contractor | A [link to a session](docs/sharing-a-session.md) with your budget, deadline and rules. They use it in a browser or a terminal, and you can watch |
| Run agents from your own application | [`aw serve`](docs/service-api.md), an HTTP API, with SDKs for Go, Rust, TypeScript and Python, and a terminal for your own page |
| Give the agent your application's tools | [Tool services](docs/aw-tool.md) over MCP, a standard way to offer tools. Their credentials stay out of the sandbox |
| Know what an agent did and what it cost | A record of every session, to read back or watch live, and [telemetry](docs/rfcs/0007-telemetry.md) for any OpenTelemetry collector |
| Run more sessions than one machine holds | [A fleet](docs/fleet.md): one server, and machines that connect to it, with Docker or on Kubernetes |

[AgentFellows](https://github.com/agentfellows/agentfellows) runs its agents on it.

## What it enforces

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

The words used throughout:

| Word | What it means here |
|---|---|
| **Session** | One run of an agent, from start to end, with its own limits and record |
| **Session file** | The YAML file that sets a session's limits. The docs also call it the manifest |
| **Harness** | The agent program that runs in the sandbox, such as OpenCode |
| **Sandbox** | The container the agent runs in |
| **Gateway** | The part of `aw` that every model call passes through |
| **Edge** | A small proxy beside the sandbox that every network connection passes through |
| **Ledger** | The record of every session, a SQLite database on your machine |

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

`make image` builds an image for each agent: Claude Code, OpenCode, pi, goose and Codex. It also builds `base`, which holds no agent and is there to [build your own image on](docs/rfcs/0039-a-base-image-to-build-on.md). For Apple's containers, run `make image-apple` instead.

You can also skip all of this and install the newest release with `go install github.com/agentfellows/agent-workspace/cmd/aw@latest`. A released `aw` downloads its images the first time a session needs them ([how](docs/rfcs/0024-sandbox-images.md)).

## Run a session

The examples run OpenCode. With an Anthropic key:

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
aw: session TB7RVK2M9QXDH4WE completed: 3 requests, 7099 tokens, $0.0000
```

`TB7RVK2M9QXDH4WE` is the session's ID. Commands take it, or its first few characters.

Without `--prompt`, the agent opens in your terminal. A session's files are in `~/.agent-workspace/sessions/ID/`.

## Commands

| Command | What it does |
|---|---|
| `aw run -f FILE` | Runs a session, with the agent in your terminal |
| `aw run -f FILE --prompt "..."` | Runs a session by itself, and prints the result |
| `aw watch ID` | Shows a session's time, spend and events as they happen |
| `aw sessions` | Lists every session, with its outcome and cost |
| `aw events ID` | Prints a session's record, as JSON lines |
| `aw workspaces` | Lists the workspaces kept between sessions |
| `aw manifest validate FILE` | Checks a session file |
| `aw prices [MODEL]` | Shows the price table in effect, or one model's price |
| `aw serve` | Runs sessions for an application, over HTTP |
| `aw app add NAME`, `list`, `set`, `new-key`, `drop-key`, `remove` | Gives each application that shares a service its own key |
| `aw fleet start` | Runs the server of a fleet |
| `aw fleet join-code`, `workers`, `drain`, `resume`, `remove` | Manage the fleet's machines |
| `aw worker join`, `aw worker start` | Make this machine part of a fleet, and run its sessions |

The build puts it at `bin/aw`. `aw run -h`, `aw serve -h`, `aw fleet start -h` and `aw worker start -h` list the flags.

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
| `AW_API_KEY` | The owner's key for `aw serve` and a fleet, which may do everything. By default one is created in `$AW_HOME/api-key` |
| `AW_DATABASE_URL` | The Postgres database of a fleet's server |
| `AW_FLEET` | The fleet's server, for `aw app` and the `aw fleet` commands that manage it |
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
  harnesses: [opencode]
  model: claude-sonnet-5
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
| `agent` | The harnesses allowed (required: `aw` never picks one for you), the model, its effort and its permissions |
| `budget` | Tokens and dollars for the whole session |
| `network` | `deny` with an allow list, or `allow` |
| `tools` | Your application's own tools, served over MCP (a standard way to offer tools to an agent), that the agent may call. Name some of a service's tools, and the agent gets only those |

## Agents and sandboxes

| Harness | Agent |
|---|---|
| `opencode` | [OpenCode](https://opencode.ai) |
| `claude-code` | [Claude Code](https://www.anthropic.com/claude-code) |
| `pi` | [pi](https://github.com/earendil-works/pi) |
| `goose` | [goose](https://github.com/aaif-goose/goose). Needs a prompt: it cannot open in your terminal |
| `codex` | [Codex](https://github.com/openai/codex), with OpenAI's models only ([how](docs/pricing.md#openais-models)) |
| `talk` | No agent program and no sandbox: `aw` holds the conversation itself, for an agent that only talks and calls tools. Through `aw serve` only |

All but Claude Code need `agent.model` in the session file.

**Claude Code has terms of its own.** The other agents are open source. Claude Code is Anthropic's product, under [Anthropic's terms](https://code.claude.com/docs/en/legal-and-compliance). They say each end user of a product that runs Claude Code pays Anthropic for their own use. In a session here, your key pays. So before you give a Claude Code session to people outside your organisation, read that page and ask Anthropic if you are unsure, or choose another agent.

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

To give your own users an agent, start with [Building an application](docs/building-an-application.md): a small web page with a Start button, a terminal and a result. The SDKs for [Go](sdk/go), [Rust](sdk/rust), [TypeScript](sdk/typescript) and [Python](sdk/python) do the same from code. For other languages there is an [OpenAPI file](docs/openapi.json). [How the service API works](docs/service-api.md) has every request and answer.

To reach it from another machine it needs HTTPS: see [serving over TLS](docs/service-api.md#serving-over-tls), or [one cloud server](docs/cloud-server.md) for the whole setup.

## Let someone else use a session

A session can be shared: you send a link, and someone uses the agent from their browser, or over SSH, under your budget and rules, while you watch their terminal live. It is off unless the session file has `sharing: {join: true}`. [Sharing a session](docs/sharing-a-session.md) shows how, and how to put the terminal in your own page.

## Where it runs

An application's code stays the same in each. Only the address changes.

| You have | Use |
|---|---|
| A laptop | `aw run`, or `aw serve` beside your application |
| One server | [`aw serve` behind HTTPS](docs/cloud-server.md). The right start for most teams |
| Many machines, or Kubernetes | [A fleet](docs/fleet.md): `aw fleet start` on one, `aw worker start` on the others |
| An AWS account, and no wish to run machines for the sandboxes | [`aw serve --sandbox lambda`](docs/aws-lambda.md). New: checked on AWS, not yet used for long |

## When something goes wrong

| You see | What to do |
|---|---|
| `set AW_UPSTREAM_API_KEY ...` | Export your model key in the terminal that runs `aw` |
| `Unable to find image 'agent-workspace/...'`, or `the edge image ... is missing` | Run `make image`, or `make image-apple` for Apple's containers |
| `getting the image ...` fails | A released `aw` downloads its images from `ghcr.io`, and Claude Code from npm. Check that this machine reaches both, or set `AW_IMAGE_REGISTRY` to a copy |
| `agent.harnesses: required` | Name the agent in the session file, such as `agent: {harnesses: [opencode], model: claude-sonnet-5}` |
| `harness "..." needs agent.model` | Set `agent.model` in the session file |
| `warning: not enforced by this sandbox: [...]` | The session runs, but nothing holds the agent to the limits listed. `--sandbox none` is the usual cause |
| The agent cannot download a package | Look for `network.blocked` in `bin/aw events ID`, and add its host to `network.allow` |
| The agent says it failed to log in | Check the last line `aw` printed. An agent often reports a used-up budget this way |
| A container named `aw-ID` is left running | `aw` was killed before it could clean up: see [workspace lifecycle](docs/workspace-lifecycle.md) |

## Documentation

| Page | Read it to |
|---|---|
| [Architecture](docs/architecture.md) | See the parts, and what each one trusts. Start here to change the code |
| [Headless sessions](docs/headless-sessions.md) | Follow a session with nobody at the terminal, and learn how each one can end |
| [Session file](docs/rfcs/0001-session-manifest.md) | Look up a field |
| [Service API](docs/service-api.md) | Call `aw serve` from your application |
| [Sharing a session](docs/sharing-a-session.md) | Send someone a link, or put the terminal in your own page |
| [Tools](docs/aw-tool.md) | Let the agent call your application |
| [Network](docs/edge.md) | Know what a sandbox can reach, and what is always refused |
| [Sandbox runtimes](docs/sandbox-runtimes.md) | Give each session a kernel of its own, for code you do not trust |
| [Workspace lifecycle](docs/workspace-lifecycle.md) | Find a session's files, or clean up after a crash |
| [Pricing](docs/pricing.md) | Understand a cost, or price a model yourself |
| [One cloud server](docs/cloud-server.md) | Put it on a server, with HTTPS, a firewall and backups |
| [A fleet](docs/fleet.md) | Run sessions on many machines, or on Kubernetes |
| [Sandboxes on AWS](docs/aws-lambda.md) | Give each session a virtual machine on AWS |
| [Decisions](docs/decisions/), [RFCs](docs/rfcs/), [milestones](docs/milestones/) | Learn why it is built this way, and what comes next |

## Repository layout

```text
cmd/aw/            the aw command
cmd/aw-tool/       the command agents use to call their application's tools
cmd/aw-shim/       holds a shared session's terminal inside its sandbox
internal/
  manifest/        reads and checks the session file
  session/         a session from start to end
  sandbox/         Docker, Apple containers, AWS Lambda and none
  edge/            the sandbox's only way out
  gateway/         the model proxy: key, metering, budget
  upstream/        the model providers aw serve may use
  ledger/          the record of each session
  relay/           a shared session's pages: who may type, who may watch
  shim/            the terminal held by aw-shim
  replay/          works out a session's state from its record
  apps/            the applications that share a service, and their keys
  controlplane/    aw serve
  fleet/           a fleet's server, and a worker's connection to it
  record/          answers questions about a session, for both
  workspace/       workspaces kept between sessions
  tui/             aw watch
images/            a sandbox image per agent, the edge's, and aw's own
deploy/            set-ups for Kubernetes and AWS
sdk/               the SDKs for Go, Rust, TypeScript and Python, and the browser terminal
examples/          a sample application, session files, and a tool service
docs/              how it works, decisions, RFCs, milestones
```

## Status

Early: it runs, and is tested with real agents on macOS and Linux, but the API and the session file may change before 1.0. Shared sessions go on through a restart of `aw serve`, and the others end with it. The fleet is new: it is checked on three machines and on AWS's Kubernetes, not yet over days. On Linux, run `aw` as an ordinary user: as root, the sandbox cannot write to its workspace.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report a vulnerability privately, as [SECURITY.md](SECURITY.md) says.

## License

[Apache License 2.0](LICENSE).
