# Measurements

The trials behind agent-workspace's RFCs: in each folder the scripts, every trial's output, rounds set aside included, and a README indexing them.

| Folder | What | RFC |
|---|---|---|
| [`goose`](goose/README.md) | goose and OpenCode on five support desk tasks, outside agent-workspace | [0030](../docs/rfcs/0030-goose-harness.md) |
| [`builtins`](builtins/README.md) | The tools each harness offers at each level of built-in tools | [0029](../docs/rfcs/0029-built-in-tools-by-level.md) |
| [`long-calls`](long-calls/README.md) | Whether a harness waits for a tool call that takes minutes | [0031](../docs/rfcs/0031-subagents-and-long-tool-calls.md) |
| [`cloud-sandboxes`](cloud-sandboxes/README.md) | Whether AWS Lambda MicroVMs can hold a session's sandbox | [0033](../docs/rfcs/0033-running-in-the-cloud.md) |

`builtins` and `long-calls` use a stand-in model, a small server that answers as Anthropic's Messages API does and logs what each harness sends it, so they need no model key. None of the scripts needs more than Python's standard library, but `cloud-sandboxes`, which is Go and needs Docker or an AWS account.
