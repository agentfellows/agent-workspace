# Agent Workspace documentation

| Doc | What it's for |
|---|---|
| [architecture.md](architecture.md) | How the system fits together: components, boundaries, trust model. Start here. |
| [edge.md](edge.md) | How a sandbox reaches the network: the picture, three requests followed step by step, what is always refused, and what is recorded. |
| [headless-sessions.md](headless-sessions.md) | How a session runs with nobody at a terminal: prompt in, result and exit code out, the outcomes, permissions, and what is left behind. |
| [aw-tool.md](aw-tool.md) | How an agent calls its application's tools from the shell: using `aw-tool`, one call step by step, how it is built, writing a tool service as an MCP server, and trying it. |
| [sandbox-runtimes.md](sandbox-runtimes.md) | A kernel of its own for each Docker session on Linux: Kata or gVisor, installed, chosen with `--docker-runtime`, checked and recorded. |
| [service-api.md](service-api.md) | How an application runs sessions through `aw serve`: create, follow, read output, revoke, what is refused and what to trust. |
| [building-an-application.md](building-an-application.md) | Giving your own users an agent: a small web application from start to end, with its code. |
| [pricing.md](pricing.md) | How the gateway turns a reply into dollars: one request priced by hand, how a model finds its row, unknown models, your own prices, and how a budget stops a session. |
| [workspace-lifecycle.md](workspace-lifecycle.md) | Where a workspace's files are at each moment, and what happens to it when a session starts, ends or fails. |
| [sharing-a-session.md](sharing-a-session.md) | Letting someone else use a session from their browser, and watching them: links, settings, embedding. |
| [aws-lambda.md](aws-lambda.md) | Sandboxes on AWS, one virtual machine a session: set-up, cost, limits, removal. |
| [cloud-server.md](cloud-server.md) | Running `aw serve` and its sandboxes on one cloud server: install, HTTPS, firewall, backups, updates. |
| [fleet.md](fleet.md) | Sessions on many machines behind one server: with Docker, on Kubernetes, on AWS; joining, draining, updates. |
| [releasing.md](releasing.md) | Making a release: the version tag, the approval, and what to set up on npm and PyPI before the first one. |
| [technical-flows.md](technical-flows.md) | End-to-end flows: templates, sessions, joining, model calls, watching, ending, metering, and how applications use them. |
| [decisions/](decisions/) | **ADRs**: short, immutable records of decisions already made and why. |
| [rfcs/](rfcs/) | **RFCs**: designs for a component or interface, written before (or while) building it. |
| [milestones/](milestones/) | What each milestone delivers, its exit criteria, and current status. |

## How these fit together

- An **RFC** proposes a design. It moves `Draft → Accepted → Implemented` and can be revised
  while it's a draft.
- An **ADR** records one decision. Once accepted it isn't edited; a later ADR supersedes it.
- A **milestone** lists the RFCs and ADRs it depends on and the work that implements them.

New ADR: copy [decisions/0000-template.md](decisions/0000-template.md). New RFC: copy
[rfcs/0000-template.md](rfcs/0000-template.md). Update the index in that folder.
