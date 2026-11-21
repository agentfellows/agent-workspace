# RFC 0021: Kodelet as a headless harness

- **Status:** Accepted · built (2026-11-21)
- **Created:** 2026-11-21
- **Component:** `internal/session`, `internal/manifest`, `images/kodelet`, `Makefile`
- **Related:** [RFC 0012](0012-thin-harnesses.md) (OpenCode and pi), [RFC 0008](0008-headless-sessions.md) (headless sessions), [RFC 0003](0003-model-gateway.md) (the model gateway), [RFC 0014](0014-mcp-tool-services.md) (tool services)

## Summary

[Kodelet](https://kodelet.com) (MIT, one Go program) can run headless as `kodelet`. Like pi, it is started by a small script in its image, `aw-kodelet`, which writes Kodelet's configuration for the session: one model profile speaking the Anthropic Messages API to the session's gateway. The session token stays in `ANTHROPIC_API_KEY`, which Kodelet reads itself, so the file holds no secret, and the gateway meters and limits Kodelet exactly as it does every other harness.

## Design

```yaml
agent:
  harnesses: [kodelet]
  model: claude-sonnet-4-6   # required, as for pi and OpenCode
```

- **Launch.** `aw-kodelet` writes `~/.kodelet-aw/config.yaml` (profile `session`, provider `anthropic`, the model and small model from `AW_MODEL` and `AW_SMALL_MODEL`, `anthropic.base_url` from `ANTHROPIC_BASE_URL`, tracing and metrics off), points `KODELET_CONFIG_FILE` at it with `KODELET_CONFIG_FILE_MODE=isolated`, and runs `kodelet run --result-only` with the prompt on stdin, never in argv.
- **Output.** Kodelet prints only text. For the `json` and `stream-json` formats `aw-kodelet --json` gives the answer as one line, `{"type":"result","result":"..."}`, the shape Claude Code's final line has. Its progress goes to stderr. The exit status is Kodelet's.
- **Permissions.** `kodelet run` never asks, so it is in `neverAsks` and runs only in a sandbox that isolates the filesystem. Full permissions are what it does; tool patterns are not mapped yet and are recorded as `policy.unenforced`.
- **Tools.** The application's tool services are reached with `aw-tool` from Kodelet's bash tool, as pi reaches them. Kodelet's own MCP extension is a later step.
- **Image.** `images/kodelet` installs Kodelet's Debian package, checked against the release's checksums. The package carries the ripgrep and fd its search tools use, in `/usr/libexec/kodelet`; without them Kodelet fetches its own from GitHub at its first start, a call the edge refuses. The image is about 410 MB, against pi's 934 MB.
- **Its local server.** `kodelet run` starts a server of its own on 127.0.0.1 inside the sandbox, which holds the conversation for the run. Nothing outside the sandbox reaches it, and it ends with the sandbox.

## How it was checked

On 2026-11-21, with Kodelet 0.8.32-beta and a local model (qwen3:14b through Ollama's Anthropic-compatible API), headless sessions in the Docker and the Apple container sandboxes wrote a file, ran a command and answered as one JSON line, through the gateway with the session token, with no `network.blocked` event once the Debian package was used.

## Open

- Kodelet's version is pinned in the Dockerfile, and its releases are still marked beta.
- Kodelet's tool allow-lists (`allowed_tools`, `environment_profiles`) could carry the manifest's tool patterns.
