# RFC 0039: A base image to build on

- **Status:** Accepted 2027-01-02, built
- **Created:** 2027-01-02
- **Component:** `images/base`, `images/claude-code`, `images/*.sh`, `internal/sandbox`
- **Related:** [RFC 0024](0024-sandbox-images.md) (the published images), [RFC 0012](0012-thin-harnesses.md) (pi's start script), [RFC 0028](0028-a-checked-shell-for-opencode.md) (OpenCode's checked shell), [RFC 0030](0030-goose-harness.md) (goose's start script), [RFC 0038](0038-openai-models-and-codex.md) (Codex's start script)

## Summary

Each release publishes an image named `base`. It holds what a sandbox needs from Agent Workspace and no agent: Linux, Node, git, Python and our own programs.

It replaces `claude-code-base`, which held almost the same under a name that pointed at one agent. A released `aw` still builds Claude Code's image on it, on the user's own machine.

The base is also for you. Add an agent's program to it, and you have a sandbox image with the version of the agent you chose.

## Motivation

**The name said the wrong thing.** `claude-code-base` holds no Claude Code, and nothing in it is about Claude Code. Someone reading the list of published images could take it for an image that ships Claude Code, which this project never does ([RFC 0024](0024-sandbox-images.md)).

**Choosing an agent's version took a developer's setup.** Every published image names one version of its agent. Someone who wanted a newer OpenCode, or an older pi, had to clone this repository and copy `aw-tool` and the start scripts into an image of their own. Step 2 of RFC 0024, the kit, would remove that need, and it is not built. A base that already holds those programs gives the same result today with a Dockerfile of four lines.

**A project's own tools.** A Python or Go project needs an image with its tools. Starting from the base keeps that image free of an agent the project does not use.

## Design

### 1. What the base holds

| Part | Where | For |
|---|---|---|
| Debian with Node 22, `git`, `ripgrep`, `curl`, `python3` | From `node:22-slim` | The agent's work, and agents installed from npm |
| `aw-tool` | `/usr/local/bin` | Sessions with tools (RFC 0014) |
| `aw-shim` | `/usr/local/bin` | Shared sessions (RFC 0005) |
| `aw-pi`, `aw-goose`, `aw-codex` | `/usr/local/bin` | Starting pi, goose and Codex for a session |
| `opencode-shell.js` | `/usr/local/lib/agent-workspace` | OpenCode's checked shell (RFC 0028) |

It runs as the user `node`, in `/workspace`. It holds no agent, so a session cannot run in it as it is.

`claude-code-base` held the first three rows. The start scripts and the checked shell are new in it. They are a few kilobytes together, and with them every agent `aw` supports can be added, where before only Claude Code could.

### 2. Where it comes from

`images/base/Dockerfile` builds it. `make image` tags it `agent-workspace/base:latest`, and each release publishes it for `linux/amd64` and `linux/arm64`:

```text
ghcr.io/agentfellows/agent-workspace/base:<version>
```

`images/claude-code/Dockerfile` starts with the same lines as the base's Dockerfile, so that it still builds by itself, with Docker and with Apple's containers. A test, `images/images_test.go`, fails when the two differ. Built one after the other, the two images share those layers.

### 3. Claude Code's image

Nothing changes for someone who uses `aw`. A released `aw` downloads `base` where it downloaded `claude-code-base`, then runs the last part of Claude Code's Dockerfile on it:

```dockerfile
FROM ghcr.io/agentfellows/agent-workspace/base:<version>
USER root
RUN npm install -g @anthropic-ai/claude-code@2.1.358
USER node
```

The install needs root, and the base ends as `node`, so the recipe changes user and changes back.

### 4. Your own image on the base

```dockerfile
FROM ghcr.io/agentfellows/agent-workspace/base:<version>
USER root
RUN npm install -g opencode-ai@1.19.6
USER node
```

```sh
docker build -t my-opencode:latest .
```

```yaml
workspace:
  image: my-opencode:latest
agent:
  harnesses: [opencode]
```

In place of `<version>`, write your `aw`'s version, which `aw version` prints, so the programs in the image match it.

The same four lines work for Claude Code, pi and Codex, with their npm packages. goose is one program to download: the lines that do so are in `images/goose/Dockerfile`. A project's tools go in the same way, with `apt-get install`.

### 5. What it does not do

The base does not make a new agent work. `aw` starts each agent with code of its own and reads what it prints. An image with an agent that `aw` has no such code for is refused as an unknown harness, whatever the image holds.

### 6. Tried

On 2027-01-02, each of the five agents was added to the base with the lines above, and `TestAgents` ran in those images against a stand-in model. All passed: the agent started, used its shell, gave the model's answer, was stopped by the owner's service when it refused a command, and was offered only its level's tools.

## Alternatives considered

- **Keep the name `claude-code-base`.** It costs nothing, and it keeps telling readers the wrong thing.
- **Build every agent's image from the base** (`FROM agent-workspace/base`). A Dockerfile would then no longer build by itself, and the order of the builds would matter for Docker, for Apple's containers and for the weekly trial of new agent versions. The gain would be small. Measured on the images AgentFellows 0.6.5 built from these Dockerfiles, Claude Code's base, OpenCode's image and pi's already shared their first six layers, 129 MB compressed, because their Dockerfiles start with the same lines. Only the layer with `aw-tool`, 3.8 MB, was a copy in each.
- **A base without the start scripts.** Only Claude Code and OpenCode without a checked shell could then be added to it.
- **Wait for the kit** (RFC 0024, step 2). The kit would let any image work with nothing of ours copied in. It needs changes to `aw` and to each sandbox provider. The base needs none, and it stays useful once the kit exists, as an image that has Node, git and Python ready.

## Security considerations

- **The base is ours, and an image built on it is not.** Such an image is an image of one's own, which is not trusted and need not be: the key, the budget, the clock and the network are held outside the sandbox (ADR 0004).
- **The agent cannot change our programs.** They belong to root, and the base runs as `node`.
- **The registry is trusted,** as for every published image (RFC 0024). Whoever can write to it could replace the base, and so Claude Code's image on every machine that builds it afterwards.

## Implementation status

Built: `images/base/Dockerfile`, `images/claude-code/Dockerfile`, `images/images_test.go`, `images/publish.sh`, `images/join.sh`, the `image` target of the `Makefile`, and `internal/sandbox/images.go`. `images/check.sh` starts Claude Code's image built on the published base and looks for the start scripts in it.

The first release after 0.5.0 publishes `base`. The `claude-code-base` images of earlier releases stay where they are, for the `aw` of those releases. A copy of the images, named with `AW_IMAGE_REGISTRY`, must hold `base` from that release on.
