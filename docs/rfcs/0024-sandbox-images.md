# RFC 0024: Sandbox images, ready-made or your own

- **Status:** Draft · step 1 built 2026-12-29, first published with 0.2.0 on 2026-12-31
- **Created:** 2026-12-05
- **Component:** `images/`, `internal/sandbox`, `internal/manifest`, `.github/workflows`
- **Related:** [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md) (limits outside the harness), [RFC 0012](0012-thin-harnesses.md) (pi's start script), [RFC 0014](0014-mcp-tool-services.md) (aw-tool), [RFC 0016](0016-apple-container-sandbox.md) (Apple's containers), [RFC 0030](0030-goose-harness.md) (goose's start script)

## Summary

Each release of agent-workspace publishes its sandbox images, so a released `aw` runs a session with nothing to build. It gets an image the first time a session needs it.

Claude Code is the exception. It is not open source, and Anthropic sets conditions on a product that preinstalls it. So the release publishes everything but Claude Code, and `aw` adds it from npm on the user's own machine, as Anthropic publishes it.

This is step 1, and it is built. Step 2, for images of one's own, is a proposal: `aw` would bring its own programs into the sandbox, as the kit, and any Linux image with an agent installed would work.

## Motivation

A sandboxed session needs two images: one with the agent, and the edge. Before step 1, the only way to get them was `make image`, which needs Go, Docker and this repository. Someone who installed `aw` from a package still had to do a developer's setup before their first sandboxed session.

The images hold Linux, Node, git and one agent. An agent working on a Python, Go or Java project cannot run its tests in them. `workspace.image` already names another image, but a working one must also contain `aw-tool`, and for pi and goose their start scripts, and nothing says so. Copying them in ties every image to a version of agent-workspace.

The agents release often. Each image named one version of its agent, and it only changed when someone remembered to.

## Step 1: ready-made images (built)

### What is published

Each is for `linux/amd64` and `linux/arm64`, under `ghcr.io/agentfellows/agent-workspace/`, and tagged by agent-workspace's version, such as `0.2.0`.

| Image | What it holds | Licence of the agent |
|---|---|---|
| `edge` | The edge | |
| `opencode` | OpenCode and our programs | MIT |
| `pi` | pi and our programs | MIT |
| `goose` | goose and our programs | Apache 2.0 |
| `base` | Our programs and no agent ([RFC 0039](0039-a-base-image-to-build-on.md)). Claude Code's image is built on it | Claude Code: Anthropic's terms, not open source |

One version for all of them is simpler than a version for each agent, which the first draft proposed. An image and the `aw` that uses it were always tried together. The cost: a newer agent needs a new release of agent-workspace.

### How `aw` finds an image

```text
 a session needs agent-workspace/opencode
        │
        ├─ aw is a build from source ──► the image `make image` made
        └─ aw is release 0.2.0 ────────► ghcr.io/agentfellows/agent-workspace/opencode:0.2.0,
                                         downloaded if this machine does not have it
```

- **A release** is an `aw` built from exactly a version tag. Any other build uses the local images, as before.
- **Claude Code:** `aw` downloads `base`, then runs the last part of `images/claude-code/Dockerfile`, which installs one fixed version from npm. The result is the local image `agent-workspace/claude-code:0.2.0`.
- **The session's clock** starts after the download. `aw` says on stderr what it is getting.
- **Any other image** in `workspace.image` is left alone.
- **`AW_IMAGE_REGISTRY`** names a copy of the images, for a company whose machines do not reach `ghcr.io`. `AW_EDGE_IMAGE` still overrides the edge.
- **`--sandbox lambda`** makes its images in AWS, with `deploy/aws/setup.sh`, and does not use these.

The images are found by tag, not by digest: the edge's image holds `aw` itself, so `aw` cannot also hold that image's digest. Whoever can write to the registry could therefore replace an image. Signing them is an open question.

### How they are checked

`images/check.sh` pushes the images to a registry on the same machine, removes them, and starts a sandbox from each as a released `aw` would. CI runs it on each change, and the release job on both kinds of processor before it pushes. The steps were also run once with Apple's containers.

### Following the agents' releases

Every image names one version of its agent. Each Monday, `.github/workflows/agents.yml` runs `images/try-newest.sh`:

```text
 newest release of each agent (npm, GitHub)
        │  newer than ours?
        ▼
 build its image ──► run sessions with it ──► one issue: agent, ours, newest, passes or fails
                     (stand-in model, no cost)
```

- **The sessions** are the test `TestAgents`. The agent has to start, use its shell and give the model's answer. In a second session the owner's service refuses the command (RFC 0027, RFC 0028), and the command must not run: a new version that skips the check must not get in unnoticed. At each level of built-in tools (RFC 0029), the model must be offered that level's tools and no others. CI runs the same test on each change.
- **A person takes the new version:** `images/versions.sh pi` writes it into the Dockerfile, for a pull request. The next release has it.
- **A package that moved** is reported too. pi did: its old package stayed at 0.73.1 for seven months and looked up to date.

The first draft had the job open a pull request. An issue needs less: the job that runs an agent's new code can write nothing in this repository.

## Step 2: images of one's own (proposal)

### 1. What the sandbox needs, and who provides it

| Part | Today | With step 2 |
|---|---|---|
| Linux, a shell, the project's tools | The image | The image |
| The agent program | The image | The image |
| `aw-tool`, `aw-shim`, the start scripts and the checked shell | Copied into the image | The kit, mounted by `aw` |

### 2. The kit

The kit is the programs `aw` adds to every sandbox: `aw-tool`, `aw-shim`, the harnesses' start scripts and their checked shells. Each release publishes it as an image, `ghcr.io/agentfellows/agent-workspace/kit:<version>`, for `linux/amd64` and `linux/arm64`, holding only those files.

Before a session's sandbox starts, `aw` extracts the kit for the sandbox's architecture into `$AW_HOME/kit/<version>/<arch>/`, once, and mounts it read-only at `/opt/aw` (Docker `:ro`, Apple's containers `readonly`). `PATH` in the sandbox starts with `/opt/aw/bin`. The agent can run the kit's programs and cannot change them.

The `none` sandbox runs on the host, where `aw` already finds the same programs beside itself; it needs no kit.

### 3. Your own image

```yaml
workspace:
  image: ghcr.io/acme/python-agent:3.13
agent:
  harnesses: [opencode]
```

An image works when it has:

- Linux, for the sandbox's architecture, with `/bin/sh`.
- The agent's program on `PATH`: `claude`, `opencode`, `pi`, `goose` or `codex`.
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

## Alternatives considered

- **Ready-made images only,** which is step 1. Any project needing more than Node and git would still need a hand-built image, with agent-workspace's files copied in, until step 2.
- **Publishing an image with Claude Code in it.** Claude Code is not open source. Anthropic's [legal page](https://code.claude.com/docs/en/legal-and-compliance) (read 2026-12-29) lets a product preinstall or run it after agreeing to Anthropic's Commercial Terms, on two conditions. Claude Code is installed and run as Anthropic publishes it, with every way of signing in left in place. And each end user pays for their own use, with their own Anthropic key, subscription or cloud provider. This project has made no such agreement, so it publishes no copy, and `aw` installs Claude Code unchanged from npm. The conditions also cover running Claude Code for other people, so read that page before you offer sessions to people outside your organisation.
- **A kit to copy into an image** (`COPY --from=.../kit`). It works without changing `aw`, but every image then holds a copy tied to one version of agent-workspace and must be rebuilt for each upgrade. It remains possible, and needs nothing from this RFC.
- **Copying the kit into the container at start** (`docker cp`). It writes into the image's own filesystem, which may be read-only, and leaves the files writable by the agent. A read-only mount has neither problem.
- **Installing the agent at the start of each session.** Every session would download the agent, needing network the session may not allow, and its version would change between sessions.

## Security considerations

- **An image of one's own is not trusted, and need not be.** The limits are enforced outside the sandbox (ADR 0004): the key is in the gateway, the network is the edge's, the budget and clock are `aw`'s. A hostile image can do no more than the agent in it.
- **The edge is always ours.** The edge enforces a session's network rules. A session file, which an application's user may write through `aw serve`, can name the agent's image but not the edge's; otherwise a session could bring an edge that lets everything out. Only the person running `aw` can change it, through `$AW_EDGE_IMAGE`.
- **The kit is read-only.** Every session on a machine mounts the same copy. An agent that could write to it could replace `aw-tool` for every session after its own.
- **The registry is trusted.** Images are found by tag, so whoever can write to it could replace the edge. Only the release job writes, after the maintainer approves.
- **The weekly job reports, and a person makes the change.** A compromised agent release reaches a published image only through a reviewed pull request and a release.

## Open questions

- Whether to sign the published images, and with what.
- Whether `aw` should refuse a `workspace.image` not on an allow list, for an `aw serve` whose applications name images on behalf of others.
- Codex and Gemini CLI, named in `KnownHarnesses` but with no image or start code: add them, or remove the names until they work. Codex also needs the gateway to speak OpenAI's API.

## Implementation status

Step 1 is built: `internal/sandbox/images.go`, `images/*.sh`, `internal/session/agents_test.go`, `.github/workflows/agents.yml`, and the `images` job in `.github/workflows/release.yml`. The images were first published with version 0.2.0, on 2026-12-31. Up to 0.5.0 the base was named `claude-code-base`; [RFC 0039](0039-a-base-image-to-build-on.md) made it `base`, for every agent. Step 2 is not started.
