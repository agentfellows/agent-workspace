# Agent Workspace for TypeScript

A client for the [Agent Workspace](https://github.com/agentfellows/agent-workspace) service: run AI coding agents in sandboxes under your rules, from your own server.

```ts
import { Client } from "@agentfellows/agent-workspace";

const client = new Client("http://127.0.0.1:7171", apiKey);
const { id } = await client.createSession({ manifest, prompt: "Summarise the open issues" });

for await (const event of client.follow(id)) {     // every event as it is written
  console.log(event.seq, event.type);
}

const session = await client.wait(id);             // outcome, exit code, totals
const out = await client.output(id);               // what the agent printed
```

Every call, and how to check a webhook, is in [How the service API works](https://github.com/agentfellows/agent-workspace/blob/main/docs/service-api.md).

The types come from the Go SDK's, so change them there and run `make api`. To run the tests, which start a real service and need Go: `npm install && npm test`.
