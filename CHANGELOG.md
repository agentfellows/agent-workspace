# Changes

What changed for people who use Agent Workspace or its SDKs. `aw` and the SDKs have the same version number. Below 1.0, a new middle number (0.1 to 0.2) may change how something works, and this page says what to do.

## Unreleased

- **The image `claude-code-base` is now `base`, and it is for every agent.** It holds Linux, Node, git, Python and Agent Workspace's own programs, and no agent. A released `aw` gets it by itself, so most people have nothing to do. If you keep a copy of the images and name it with `AW_IMAGE_REGISTRY`, copy `base` in place of `claude-code-base`.
- **Build your own image on `base`.** Add an agent's program to it, and you have a sandbox image with the version of the agent you chose: `FROM ghcr.io/agentfellows/agent-workspace/base:<version>`, then `USER root`, `RUN npm install -g opencode-ai`, `USER node`. It works for Claude Code, OpenCode, pi, goose and Codex ([how](docs/rfcs/0039-a-base-image-to-build-on.md)).

## 0.5.0, 2027-01-01

- **The supported agents are Claude Code, OpenCode, pi, goose and Codex.** A session file that names any other for a headless session is refused. If yours does, change `agent.harnesses` to one of these.
- **An agent no longer waits for an answer that was lost.** On a busy machine, the start of an answer from a tool service or a model could reach the agent without the rest. OpenCode then waited, for minutes, and did nothing. On GitHub's machines this was about 1 in 100 OpenCode sessions with a tool service. Earlier versions have this too.

## 0.4.0, 2027-01-01

- **Delete a named workspace.** `DELETE /v1/workspaces/{name}`, and `deleteWorkspace` or `delete_workspace` in the SDKs, removes it and its files for good. One that a session holds is refused.
- **The list of workspaces has `size_bytes`:** what each one's files took on disk when a session last ended with it.

## 0.3.0, 2026-12-31

- **OpenAI's models, with Codex or OpenCode.** Name an upstream of kind `openai` with your OpenAI API key, and use `agent.harnesses: [codex]` or `[opencode]`. The same budget, clock, network rules and record apply ([how](docs/pricing.md#openais-models)). It was checked with a stand-in for OpenAI, and not yet with a real key. `agent.commands.check` and `agent.builtins` work with Codex too.
- **Not tried yet: a whole session with OpenAI itself.** Sessions with these models were tested against a stand-in for OpenAI. The real service was reached, but the account had no credits, so no model has answered there yet. If something does not work, please open an issue.
- **Codex has an image of ours,** so it no longer needs `workspace.image`. An image of your own must now have `aw-codex` and `aw-tool`.
- **OpenAI's prices are those of 2026-12-31.** The GPT-6 models have a price of their own, where they were charged at the highest one in the table. `gpt-5.6-sol` costs $5 and $30 for a million tokens in and out, up from $4 and $20.
- **Joining over SSH.** Start `aw serve` or `aw fleet start` with `--ssh-addr :2222`, and a participant can use their own terminal in place of a browser. A join token then has `ssh`, with the command to run, a code to type once, and the server's fingerprint ([how](docs/sharing-a-session.md#from-a-terminal-over-ssh)).
- **The record says why a model call failed,** also when the provider sends the error inside an answer with status 200. The event is `model.failed`, or `budget.consumed` with `failed` when some of the answer came first.

## 0.2.1, 2026-12-31

**Please update: versions 0.1.0 and 0.2.0 have a security gap.**

- **Security: the model provider no longer acts for the agent.** An agent could ask the provider to search the web, fetch a page, or call an MCP server at any address. Those requests did not pass the session's network rules, so data could leave a session that had no network, and their cost was not in the budget. The gateway now refuses them. Versions 0.1.0 and 0.2.0 have this gap.
- **Claude Code's `WebSearch` does not work in a session any more,** since it is a search by the provider. To offer a search, connect a tool service that has one.
- **A spending cap no longer refuses what fits.** When a running session made a model call at the very moment another was created, that call could be counted twice, and the new session was refused. The cap itself was never broken.
- **A shared terminal comes back by itself on a fleet.** When a machine's connection broke at the moment a page connected, the page was told that the machine was not connected. It now waits for the machine for up to 10 seconds, as it was meant to.
- **`aw` says how far a download is.** Getting an agent's image the first time can take many minutes on a slow connection. `aw` now says every 15 seconds that it is still at it, and with Docker how many of the image's parts are here.

## 0.2.0, 2026-12-30

- **A session file must name its agent.** Before, a file that named none got Claude Code. If yours has no `agent.harnesses`, add `agent: {harnesses: [claude-code]}` to keep what you had. The agents have different terms, so `aw` no longer picks one for you.
- **The examples run OpenCode,** which is open source, in place of Claude Code. Claude Code works as before when you name it.
- **Codex and Gemini CLI need `workspace.image`,** since we have no image with them. Before, such a session got the Claude Code image, and failed there.
- **Choose which tools of a service an agent may call.** Add `tools: [read_issue, list_issues]` to an entry of `tools.services`. The gateway refuses the others, and the agent does not see them. Leave it out to allow them all, as before.
- **`tools.mcp.allow` is gone.** It was accepted and never enforced. Remove it, and name the tools under `tools.services` instead.
- **Ready-made sandbox images.** A released `aw` gets the images it needs by itself, the first time a session uses them. `make image` is only for a build from source. Claude Code is not open source, and Anthropic sets conditions on a product that preinstalls it. So we do not publish it: `aw` installs it from npm on your machine, as Anthropic publishes it, once for each version of `aw`.
- **`AW_IMAGE_REGISTRY`** names another place to get the images from, such as your company's copy.
- **The Claude Code image** now installs one fixed version, 2.1.358, as the images of the other agents do. Before, each build took the newest.
- **Newer agents in the images:** OpenCode 1.19.6 (was 1.18.34), pi 1.12.0 (was 0.73.1) and goose 1.64.0 (was 1.63.0).
- **If you read pi's `stream-json` output:** its `message_update` lines now hold only what was added, not the message so far. Put the pieces together, or read the whole message from `message_end`.
- **If you made your own image with pi:** install `@earendil-works/pi-coding-agent`, pi's new name on npm, and take `aw-pi` from this version. They work only together.

## 0.1.0, 2026-12-29

The first release.

- **`aw`** runs AI coding agents in sandboxes under your limits: on one machine, as a service, or as a fleet.
- **SDKs** for TypeScript (`@agentfellows/agent-workspace`), Python (`agentfellows-workspace`) and Go (`sdk/go`).
- **If you used the Python SDK from a copy of this repository:** import `agentfellows_workspace` instead of `agent_workspace`.
