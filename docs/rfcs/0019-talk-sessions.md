# RFC 0019: Talk sessions

- **Status:** Accepted · built (2026-11-14)
- **Created:** 2026-11-14
- **Component:** `internal/session`, `internal/manifest`
- **Related:** [RFC 0008](0008-headless-sessions.md) (headless sessions), [RFC 0013](0013-tool-services.md) and [RFC 0014](0014-mcp-tool-services.md) (tool services)

## The problem

Every session starts a sandbox and a harness inside it, even for an agent that only talks and calls tools: a planner, a support desk, an assistant. Each message to such an agent pays for creating the sandbox, starting the harness and removing them, and feels nothing like a conversation.

## The design

A session whose harness is `talk` has no sandbox and no harness. agent-workspace holds the conversation itself:

1. It opens each of the session's tool services through the session's gateway, as MCP (`initialize`, `tools/list`), and offers their tools to the model, a dot in a name such as `bluesky.post` written as two underscores.
2. It asks the model through the same gateway (`POST /v1/messages`), with the prompt as the first message.
3. While the model asks for tools, it calls each one through the gateway (`tools/call`) and gives the results back; at most 40 times.
4. It writes each text the model wrote as a JSON line, `{"type":"text","text":...}`, to the session's output, and ends. An answer the model could not finish, because it reached its length limit, ends the session with outcome `error`: the text so far is in the output, but half an answer is not a completed session.

Everything a session guarantees still holds, because the gateway does it: the budget and the session's expiry, the allowed models, metering, the ledger's record of every model request and tool request, and the owner's key never leaving the gateway. The conversation sends the session's token and edge secret, as an edge would; nothing else reaches the gateway. Nothing runs on the host: a talk session has no shell, so it takes no setup commands, and no files, so permissions have nothing to govern.

## Choosing it

The manifest names `talk` among `agent.harnesses`, with `agent.model`. A talk session needs no image and no named workspace; one named is still held while it runs.
