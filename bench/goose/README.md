# goose and OpenCode on five tasks

The trial in [RFC 0030](../../docs/rfcs/0030-goose-harness.md)'s "How it was checked", run on 2026-12-16 outside agent-workspace: each harness in a container, qwen3.5:9b through Ollama's Anthropic-compatible API, and a support desk's five tools as one MCP server, `desk_mcp.py`, which answers from fixed data and logs each call to `calls.jsonl`. A task is done when the calls did the work and the answer holds the fact.

| File | What |
|---|---|
| `trial.py` | Runs each task on each harness, `docker run` a run, and writes `out/<harness>-<task>-<n>.jsonl` (the harness's own output) and `results.json` |
| `goose.sh`, `opencode.sh` | Each harness's launch inside its container: goose with every extension of its own off, OpenCode with RFC 0029's `none` denials |
| `goose-default.sh`, `goose-env.sh`, `goose-json.sh`, `json-config.yaml` | Probes: goose's default extensions, a header filled from the environment, its JSON output |
| `proxy.py` | Logs the tools a harness offers the model to `offered.jsonl` |

```sh
python3 desk_mcp.py &            # on 18999
GOOSE_DIR=/path/to/goose-dir python3 trial.py 2 goose,opencode
```

## The rounds

| File | Runs | Kept |
|---|---|---|
| `results-first.json`, `calls-first.jsonl`, `trial.log` | goose and OpenCode, each task twice | OpenCode's ten: the RFC's OpenCode column. goose's are set aside: its own extensions were on, offering the model 22 tools at about 13,000 input tokens a run |
| `results.json`, `calls.jsonl`, `trial2.log` | goose again, its own extensions off | The RFC's goose column |
| `out/probe-*.jsonl`, `probe.out`, `offered.jsonl` | The probes | What section 2 of the RFC was decided from |

`out/` holds the last round's output for each run; goose's first-round output was replaced by its rerun's.
