# RFC 0024: Sandbox images, ready-made or your own

- **Status:** Draft
- **Created:** 2026-12-05
- **Component:** `images/`, `internal/sandbox`, `internal/manifest`, `.github/workflows`
- **Related:** [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md) (limits outside the harness), [RFC 0012](0012-thin-harnesses.md) (pi's start script), [RFC 0014](0014-mcp-tool-services.md) (aw-tool), [RFC 0016](0016-apple-container-sandbox.md) (Apple's containers), [RFC 0021](0021-kodelet-harness.md) (Kodelet's start script)

## Summary

A sandbox image holds the agent and the project's tools, and nothing from agent-workspace. `aw` brings its own programs into the sandbox when a session starts, as the kit, mounted read-only. Any Linux image with an agent installed then works, and an image changes only when its agent does.

Each release of agent-workspace publishes the kit and the edge. Four ready-made images, one per agent and tagged by the agent's version, let a session run with nothing to build. A guide shows how to build an image of one's own. A weekly job proposes each agent's new version, and a change is published only once a real session passes with it.

## Motivation

A sandboxed session needs two images: one with the agent, and the edge. Today the only way to get them is `make image`, which needs Go, Docker and this repository. Someone who installed `aw` from a package must still do a developer's setup before their first sandboxed session.

The images hold Linux, Node, git and one agent. An agent working on a Python, Go or Java project cannot run its tests in them. `workspace.image` already names another image, but a working one must also contain `aw-tool`, and for pi and Kodelet their start scripts, and nothing says so. Copying them in ties every image to a version of agent-workspace.

The agents release often. `claude-code`'s image takes whatever version is newest on the day it is built, so two builds can differ. The others are pinned, and only change when someone remembers to.

## Design

### 1. What the sandbox needs, and who provides it

| Part | Today | With this RFC |
|---|---|---|
| Linux, a shell, the project's tools | The image | The image |
| The agent program | The image | The image |
| `aw-tool`, `aw-pi`, `aw-kodelet` | Copied into the image | The kit, mounted by `aw` |
| The edge | The edge image | The edge image, published |

### 2. The kit

The kit is the programs `aw` adds to every sandbox: `aw-tool` and the harnesses' start scripts. Each release publishes it as an image, `ghcr.io/kannandreams/agent-workspace/kit:<version>`, for `linux/amd64` and `linux/arm64`, holding only those files.

Before a session's sandbox starts, `aw` extracts the kit for the sandbox's architecture into `$AW_HOME/kit/<version>/<arch>/`, once, and mounts it read-only at `/opt/aw` (Docker `:ro`, Apple's containers `readonly`). `PATH` in the sandbox starts with `/opt/aw/bin`. The agent can run the kit's programs and cannot change them.

The `none` sandbox runs on the host, where `aw` already finds the same programs beside itself; it needs no kit.

### 3. Published images

Two kinds, each built for `linux/amd64` and `linux/arm64`, each moving with its own version:

| Image | Tagged by | Rebuilt when |
|---|---|---|
| `ghcr.io/kannandreams/agent-workspace/edge` | agent-workspace's version | agent-workspace is released |
| `ghcr.io/kannandreams/agent-workspace/kit` | agent-workspace's version | agent-workspace is released |
| `ghcr.io/kannandreams/agent-workspace/claude-code` | Claude Code's version | Claude Code releases |
| `ghcr.io/kannandreams/agent-workspace/opencode` | OpenCode's version | OpenCode releases |
| `ghcr.io/kannandreams/agent-workspace/pi` | pi's version | pi releases |
| `ghcr.io/kannandreams/agent-workspace/kodelet` | Kodelet's version | Kodelet releases |

The agent images all share one base, Debian with Node and git. An image for another distribution or language is one's own (section 4).

An agent-workspace fix changes `aw`, the kit and the edge, and no agent image. A new agent version changes that agent's image, and nothing of agent-workspace. Neither multiplies the other.

`aw` uses the edge and the kit of its own version, so an upgrade never mixes an old edge with a new gateway. Each release of `aw` also names, for each agent, the image it was tested with, by digest. `aw` pulls every image by digest: a tag moved later on the registry does not change what an installed `aw` runs.

A build from source, whose version is `dev`, keeps today's local names, `agent-workspace/<name>:latest`, built by `make image`. `$AW_EDGE_IMAGE` and `workspace.image` still override any default.

When an image is missing, Docker pulls it; for Apple's containers, `aw` runs `container image pull` first. The session records `sandbox.image` with the image's name and digest.

### 4. Your own image

```yaml
workspace:
  image: ghcr.io/acme/python-agent:3.13
agent:
  harnesses: [opencode]
```

An image works when it has:

- Linux, for the sandbox's architecture, with `/bin/sh`.
- The agent's program on `PATH`: `claude`, `opencode`, `pi` or `kodelet`.
- Whatever the project needs: its language, its build tools, `git`.

It needs nothing from agent-workspace. A Dockerfile can be this short:

```dockerfile
FROM python:3.13-slim
RUN apt-get update && apt-get install -y --no-install-recommends git nodejs npm \
 && npm install -g opencode-ai@1.18.34
```

The image's user does not matter on Linux, where `aw` runs the sandbox as the host user (`--user`, with its own home). On macOS the image's user must be able to write `/workspace`.

`aw manifest validate` does not pull an image. When the agent's program is missing, the session ends as `error` with `sandbox.failed` naming the program and the image.

A new guide, `docs/own-image.md`, holds this section, with a Dockerfile for each agent.

### 5. Following the agents' releases

Every image pins its agent's version, `claude-code`'s included. A weekly workflow:

1. Reads each agent's newest release: npm for Claude Code, OpenCode and pi, GitHub releases for Kodelet.
2. When one is newer than the pin, opens a pull request changing that one line.
3. CI builds that image and runs a headless session with it against a stand-in model, the test that fails when an agent changes how it starts or what it prints.

Merging publishes that agent's image under its new tag. An installed `aw` keeps using the digest it was released with; the next release of `aw` names the new one.

If following four agents becomes too much work, the ready-made images can stop, and sections 2 and 4 still work on their own.

## Alternatives considered

- **Ready-made images only.** Simplest, but any project needing more than Node and git would still need a hand-built image, with agent-workspace's files copied in.
- **A kit to copy into an image** (`COPY --from=.../kit`). It works without changing `aw`, but every image then holds a copy tied to one version of agent-workspace and must be rebuilt for each upgrade. It remains possible, and needs nothing from this RFC.
- **Copying the kit into the container at start** (`docker cp`). It writes into the image's own filesystem, which may be read-only, and leaves the files writable by the agent. A read-only mount has neither problem.
- **Installing the agent at the start of each session.** Every session would download the agent, needing network the session may not allow, and its version would change between sessions.

## Security considerations

- **An image of one's own is not trusted, and need not be.** The limits are enforced outside the sandbox (ADR 0004): the key is in the gateway, the network is the edge's, the budget and clock are `aw`'s. A hostile image can do no more than the agent in it.
- **The edge is always ours.** The edge enforces a session's network rules. A session file, which an application's user may write through `aw serve`, can name the agent's image but not the edge's; otherwise a session could bring an edge that lets everything out. Only the person running `aw` can change it, through `$AW_EDGE_IMAGE`.
- **The kit is read-only.** Every session on a machine mounts the same copy. An agent that could write to it could replace `aw-tool` for every session after its own.
- **Pulling by digest** means a compromised registry tag cannot change the edge or the kit under an installed `aw`.
- **The weekly job proposes, and a person merges.** A compromised agent release reaches a published image only through a reviewed pull request and a release.

## Open questions

- Whether to sign the published images, and with what.
- Whether `aw` should refuse a `workspace.image` not on an allow list, for an `aw serve` whose applications name images on behalf of others.
- Codex and Gemini CLI, named in `KnownHarnesses` but with no image or start code: add them, or remove the names until they work. Codex also needs the gateway to speak OpenAI's API.

## Implementation status

Not started.
