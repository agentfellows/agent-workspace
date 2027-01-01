# Built-in tools by level

The trial in [RFC 0029](../../docs/rfcs/0029-built-in-tools-by-level.md)'s "Tried", run on 2026-12-14 in Docker through `aw run`: Claude Code and OpenCode at each level of `builtins`, `none`, `files`, `shell`, and `shell` with a check (`guarded`), each given one tool service with one tool, `greet`.

| File | What |
|---|---|
| `<harness>-<level>.yaml` | Each session's manifest; `claude-code-unset.yaml` sets no level |
| `model.py`, `model2.py`, `model3.py` | Stand-ins for the Messages API, each logging the tools offered; the later ones also ask for scripted shell commands (`script.json`) to try a checked shell |
| `checker.py`, `checker2.py`, `checker3.py` | Tool services that check commands (RFC 0027): `rm ` is refused, the rest run |
| `<harness>-<level>.out`, `.err` | What `aw run` printed |
| `m.log`, `model.log`, `c2.log`, `c3.log` | The tools offered in each request and the checks made; `m.log.raw` is every request in full |

The logs are those of each script's last run; an earlier run of the same script was written over. The RFC's table was read from `m.log`. The logs also hold the requests of an agent that is no longer supported.
