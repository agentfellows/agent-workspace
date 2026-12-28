# What an OpenTelemetry receiver keeps of a session

For [RFC 0007](../../docs/rfcs/0007-telemetry.md). Can [agent-top](https://github.com/kannandreams/agent-top) take a session's telemetry as it is, and what does it drop?

The script sends one invented session to `agent-top serve --listen`: a model call, a failed tool call, a blocked connection, then the turn and the session. It uses a temporary home, so it reads no real transcript. Nothing is charged.

```sh
python3 -I bench/otlp-receiver/run.py     # a few seconds; needs agent-top installed
```

## Round 1, 2026-12-28, agent-top 0.34.0

| Sent | Kept? |
|---|---|
| Model, provider, tokens, times | Yes |
| The tool's name, and that it failed | Yes |
| That a connection was blocked | Yes, as a span's name |
| Which host was blocked | **No** |
| The session's outcome, and the cost `aw` charged | **No.** It works out a cost from its own price table |
| The application's run ID, and which `aw` sent it | **No** |

Also seen:

- Sending the same spans twice stores them once. It keeps the first copy of a span, so one must be sent only when it has ended.
- Spans whose parent has not arrived yet are taken.
- Log records are answered with 200 and not stored, so an event sent as a log would be lost there without an error.
- The harness is shown as `otel`, not as Claude Code.
