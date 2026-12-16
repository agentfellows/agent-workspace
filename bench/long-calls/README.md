# Tool calls that take minutes

The trial in [RFC 0031](../../docs/rfcs/0031-subagents-and-long-tool-calls.md)'s "How it was checked", run on 2026-12-16: each harness's image in Docker through `aw run`, with a stand-in model, `model.py`, that calls the session's one tool, `slow`, from `slow_mcp.py`, which answers after `SLOW` seconds (330 by default, 5½ minutes).

```sh
SLOW=330 python3 slow_mcp.py &   # on 18997
python3 model.py &               # on 18996
./run.sh goose pi kodelet opencode claude-code   # needs aw built into this folder
```

| File | What |
|---|---|
| `<harness>.yaml` | Each session's manifest; `off-*.yaml` add `builtins: files` and `subagents: off` |
| `<harness>.out`, `.err` | What `aw run` printed |
| `model.log` | The tools each harness offered, and each result as the model received it, or none |
| `calls.log`, `exits.log` | Each call's start and end, and each session's end |

The logs hold the last round only: `calls.log` the 4¾-minute calls with OpenCode's `timeout` and Claude Code's `MCP_TOOL_TIMEOUT` set, then the two `off-` sessions, whose tool lists are the RFC's last paragraph. The 5½-minute rounds were written over; their results are in the RFC's table.
