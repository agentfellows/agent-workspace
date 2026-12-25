# RFC 0033: Sandboxes on another machine: Cloudflare and AWS Lambda MicroVMs

- **Status:** Draft
- **Created:** 2026-12-25
- **Component:** `internal/sandbox`, `internal/session`, `internal/controlplane`, `cmd/aw-shim` (shared with RFC 0005), `images/`
- **Related:** [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0010](../decisions/0010-sandbox-interface-free-of-docker-assumptions.md), [RFC 0005](0005-relay-and-joining.md), [RFC 0006](0006-sandbox-network-policy.md) (section 10), [RFC 0009](0009-persistent-workspaces.md), [RFC 0024](0024-sandbox-images.md), [RFC 0025](0025-serving-over-tls.md)

## Summary

Today a session's sandbox runs on the same machine as `aw`. This RFC lets it run somewhere else, on a service that starts a small virtual machine for each session and charges by the second. It names the parts every such service needs, compares two of them, Cloudflare Containers and AWS Lambda MicroVMs, and sets a trial for each. One is built only after its trial passes. Docker stays the default.

`aw serve` itself does not become serverless. It holds the owner's model key and the record, so it stays on a machine of the owner's.

**What this RFC says about the two services comes from their documentation, read on 2026-12-25. Neither has been tried.**

## Motivation

- **Many sessions at once.** One server runs as many sandboxes as its memory holds. A service adds machines as they are needed, and costs nothing for sandboxes when no session runs.
- **A kernel of its own.** Each session gets one, with no KVM or gVisor to set up ([RFC 0026](0026-a-kernel-of-their-own-on-linux.md)).
- **A small server is enough.** `aw serve` needs little memory of its own.

If we do nothing, owners who outgrow one server must run several and divide the sessions between them.

## What ties the sandbox to one machine today

| Today | Why it fails on another machine |
|---|---|
| The workspace, inputs, skills and command settings are folders of the host, mounted in the sandbox | There is no shared disk |
| Each session's gateway listens on a loopback port of the host | The sandbox cannot reach it |
| The edge is a container beside the sandbox | The service runs its own network |
| Commands are started with `docker exec` | There is no Docker to ask |

ADR 0010, still Proposed, takes these assumptions out of `sandbox.Provider`. **This RFC needs it accepted first.**

## Design

### 1. The picture

```text
 the owner's machine                                   the service
 ───────────────────                                   ───────────
 aw serve                                              one virtual machine a session
   session, record                                       aw-shim, then the agent
   ├── files in, checkpoints out ◄───── TLS ─────►       /workspace, /inputs, /skills
   ├── commands, terminal        ◄───── TLS ─────►
   └── gateway: key, budget      ◄───── TLS ─────  the guard, outside the virtual machine:
                                                       the only way out. Adds the edge secret,
                                                       lets through network.allow
```

The guard is what the edge is for Docker. It must be outside the virtual machine, where the agent cannot reach it (ADR 0004).

### 2. Files

- **In:** the provider packs the workspace, inputs, skills and command settings, and unpacks them in the sandbox before `setup` runs. Inputs, skills and command settings must be read-only to the agent there too.
- **Checkpoints:** the workspace is copied back at an interval while the session runs, and once more when the harness has exited. A service may stop a machine without asking, so only what was copied back is safe.
- **Out:** the last checkpoint replaces the workspace on the owner's machine, whole or not at all.
- **An archive from a sandbox is hostile.** Unpacking refuses absolute paths, `..`, links that leave the workspace, device files, and anything over a size and file-count limit.

### 3. Reaching the gateway

`aw serve` gives remote sandboxes one address, over TLS, which passes each call to its session's gateway. A call needs both secrets it needs today: the session token, which the sandbox holds, and the edge secret, which only the guard holds. A token taken out of a sandbox is therefore useless elsewhere.

This makes the gateway reachable from the internet for the first time. The address must refuse unknown sessions without saying which exist, limit failed attempts, and stop answering for a session when it ends.

### 4. Commands and the terminal

`aw-shim` (RFC 0005) is the sandbox's first process. It starts commands, passes their output, and reports their exit codes. Where a service has its own way to run a command, the provider may use that.

The agent shares the machine with the shim. The shim runs as another user, so that the agent can neither stop it nor speak as it.

### 5. When the machine is lost

The session ends as `error`, with a reason that says the sandbox was lost, and the workspace is as the last checkpoint left it. The record is complete, since it never was in the sandbox. Starting again by itself is left out: the agent's conversation is gone with the machine, and running a prompt twice may do its work twice.

### 6. What is enforced

A provider reports only what it holds, as every provider does. A session file it cannot honour is refused before anything starts, such as `github.com:22` in `network.allow` on a service that passes only HTTP and HTTPS. `session.created` records the provider, so the record says that the session's files left the owner's machine.

## The two services

| Need | Cloudflare | AWS Lambda MicroVMs |
|---|---|---|
| A kernel a session | Yes: [a microVM each][cf-arch] | Yes: a microVM each |
| Longest session | [No fixed limit][cf-faq], but a host restart can stop it at any time | [8 hours][aws-launch], suspended time included |
| Deny all, allow some | [Yes][cf-out]: no internet by default, chosen hosts through handlers that run outside the machine. HTTP and HTTPS only, 128 entries at most | [Public internet by default][aws-net]. A VPC connector sends traffic through a network of the owner's. No allow-list by host name found |
| Changing the rules while it runs | [Yes][cf-out] | [No][aws-net] |
| Run a command, terminal | [Built in][cf-api], with a terminal | No such call found. A shell exists, [not for production][aws-net] |
| Reaching the machine | Only through a [Worker][cf-arch], a program of ours on Cloudflare | An [HTTPS address][aws-net] a machine, with a token |
| Files after a stop | [Lost][cf-faq]. Snapshots are in public beta | Kept while suspended |
| Idle | Work inside [does not count as activity][cf-life]: a connection must stay open | [Suspended][aws-launch] when no traffic comes in, if so configured |
| Image | Any Dockerfile, [`linux/amd64`][cf-arch], [no larger than the machine's disk][cf-lim] | [Built by AWS][aws-img] from a Dockerfile, ARM64 or x86_64 |
| Largest machine | [8 processors, 24 GiB][cf-lim] by default limits | [4 processors and 8 GB, up to 16 and 32 GB at peak][aws-img] |
| No cloud rights for the agent | The machine is given none | [The role is optional][aws-sec] |
| Can the owner host it | No | No |

**Rough cost** of 1 processor and 2 GB for an hour, the disk and requests left out, worked out from [Cloudflare's][cf-price] and [AWS's][aws-price] prices: about $0.09 on Cloudflare when the processor is busy all hour, and less when it waits for the model, since only processor time used is charged; about $0.13 on AWS. Cloudflare also needs a plan at $5 a month. The AWS rates came from a summary of its page and must be checked.

### Cloudflare

- **The guard** is a Worker that agent-workspace ships and the owner deploys to their own account. Its handlers send model calls to `aw serve`, adding the edge secret, let through the hosts in `network.allow`, refuse the rest, and report both, so the record has its `network.allowed` and `network.blocked` events.
- **HTTPS** to an allowed host is opened by Cloudflare at the handler, unlike our edge, which passes it on unread. Tools in the sandbox must trust Cloudflare's certificate, and some keep a list of their own. This also means the owner's Worker can read that traffic, which the documentation of this provider must say.
- **The language:** a Worker is written in TypeScript here, as the page of RFC 0005 is. It stays small, and holds no rule that `aw` could decide.

### AWS Lambda MicroVMs

- Not to be confused with Lambda functions, which stop after 15 minutes and do not fit.
- **The guard** is our edge, on a machine in a private network of the owner's. A VPC connector sends the sandbox's traffic there, and a security group allows nothing else. The owner has that machine and network to run, and pay for, all the time.
- **Which session is calling?** With one edge for many sessions, it must tell them apart by more than what the sandbox says of itself. An open question below.
- **The shim** serves commands on the machine's HTTPS address, since AWS offers no call for them.

## Why Cloudflare's trial goes first

It has the two hardest parts already: a network closed by default with a guard outside the machine, and commands with a terminal. AWS is the better fit where an owner already runs in AWS or needs a session's files kept while it is suspended.

## The trials

Each trial is a few scripts in `bench/remote-sandboxes/`, with every run's output kept. They use a real agent and a throwaway account, and nothing is added to `internal/` until one passes.

| Check | Passes when |
|---|---|
| Closed network | From inside, as the agent's user and as root: other hosts, raw IP addresses, other ports, UDP, DNS lookups, private ranges and the cloud's metadata address all fail |
| Allowed hosts | `npm ci`, `pip install` and `git clone` work through `network.allow` |
| Model calls | The agent reaches the model through the gateway only, replies stream, and the budget stops it |
| Stolen token | The session token, used from another machine, is refused |
| Neighbours | One session's sandbox cannot reach another's |
| Files | A 200 MB workspace goes in and comes back the same, with its modes and links |
| Lost machine | Killed during a run, the workspace is back at its last checkpoint |
| Long session | Two hours, with ten quiet minutes in it, is not stopped or suspended |
| Time | Start to the agent's first model call is measured, beside Docker's |
| Clean end | After an end, a revoke and a killed `aw`, nothing is left running or charged |

A service that fails **closed network**, **stolen token** or **neighbours** is not built. The others can be weighed.

## Build order

1. Accept ADR 0010, and change `sandbox.Provider` to match, Docker behaving as before.
2. Run the Cloudflare trial, then the AWS one. Record both here and choose.
3. Build the shared parts: files, the gateway's address, `aw-shim`.
4. Build the chosen provider, behind ADR 0010's conformance tests.

## Alternatives considered

- **Several servers with Docker.** No new provider, and everything stays with the owner. It needs something to divide sessions between servers, and pays for idle ones. It stays the answer for owners who may not let files leave their machines.
- **Fargate.** It also gives [each task its own virtual machine][fargate]. How it compares with MicroVMs has not been looked into.
- **E2B, Daytona and other sandbox services.** E2B documents [allow and deny lists][e2b]. The shared parts of this RFC serve them too; two services are enough to test the design.
- **`aw serve` serverless as well.** The gateway holds live connections, the clock and the key, and the record is a SQLite file. All would need designing again.
- **No guard, only settings inside the sandbox.** The agent could change them (ADR 0004).

## Security considerations

- **The files leave the owner's machine.** The service could read them, and the session token. It never gets the model key, but on Cloudflare the guard holds the edge secret in the owner's account.
- **The gateway faces the internet** (section 3). This is the largest new risk, and is why the stolen-token check cannot be waived.
- **The cloud account's credential** stays with `aw serve`, with rights only to start and stop these sandboxes. It never enters a sandbox or the record.
- **A runaway bill.** A sandbox left running costs money. Besides ending each session's machine, `aw serve` looks for machines with no live session when it starts, and each is given the service's own time limit where there is one.
- **Archives from the sandbox** are treated as hostile (section 2).

## Open questions

- **AWS:** can the metadata address be reached from inside, and what does it give with no role? In which regions is it offered, and how many can run at once? The pages read did not say.
- **AWS:** how does a shared edge know which session a connection comes from? An edge a session is safe but slower and dearer.
- **Checkpoints:** how often, and are only changed files sent? Measured in the trial.
- **Images:** who builds and stores them for each service? RFC 0024 plans published images, which this would use.
- **Warm sessions** ([RFC 0032](0032-warm-sessions.md)): supported from the start, or refused until later?
- **Names:** `--sandbox cloudflare` and `--sandbox lambda`?

## Implementation status

Not started.

[cf-arch]: https://developers.cloudflare.com/containers/platform-details/architecture/
[cf-faq]: https://developers.cloudflare.com/containers/faq/
[cf-out]: https://developers.cloudflare.com/containers/platform-details/outbound-traffic/
[cf-api]: https://developers.cloudflare.com/containers/api/durable-object-container/
[cf-life]: https://developers.cloudflare.com/sandbox/concepts/lifetime/
[cf-lim]: https://developers.cloudflare.com/containers/platform-details/limits/
[cf-price]: https://developers.cloudflare.com/containers/pricing/
[aws-launch]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-launching.html
[aws-net]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-networking.html
[aws-img]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-images.html
[aws-sec]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-security.html
[aws-price]: https://aws.amazon.com/lambda/pricing/
[fargate]: https://docs.aws.amazon.com/AmazonECS/latest/developerguide/fargate-security-considerations.html
[e2b]: https://docs.e2b.dev/network/internet-access
