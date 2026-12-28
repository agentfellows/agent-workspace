# Agent Workspace for Python

A client for the [Agent Workspace](https://github.com/agentfellows/agent-workspace) service: run AI coding agents in sandboxes under your rules, from your own server.

```python
from agent_workspace import Client

client = Client("http://127.0.0.1:7171", api_key)
session = client.create_session({"manifest": manifest, "prompt": "Summarise the open issues"})

for event in client.follow(session["id"]):         # every event as it is written
    print(event["seq"], event["type"])

session = client.wait(session["id"])               # outcome, exit code, totals
out = client.output(session["id"])                 # what the agent printed
```

Every call, and how to check a webhook, is in [How the service API works](https://github.com/agentfellows/agent-workspace/blob/main/docs/service-api.md).

The types come from the Go SDK's, so change them there and run `make api`. To run the tests, which start a real service and need Go: `python3 -m unittest`.
