# RFC 0033: Running in the cloud: `aw serve` and its sandboxes together

- **Status:** Draft
- **Created:** 2026-12-25, rewritten 2026-12-26 for the maintainer's decision below
- **Component:** `internal/sandbox`, `internal/session`, `internal/edge`, `cmd/aw-shim`, `images/`
- **Related:** [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0010](../decisions/0010-sandbox-interface-free-of-docker-assumptions.md), [RFC 0005](0005-relay-and-joining.md), [RFC 0006](0006-sandbox-network-policy.md) (section 10), [RFC 0009](0009-persistent-workspaces.md), [RFC 0024](0024-sandbox-images.md), [RFC 0025](0025-serving-over-tls.md)

## Summary

`aw serve` and its sandboxes run in the same place: **both on your own machine, or both in the cloud** (maintainer, 2026-12-25).

Both can already be in the cloud: rent a server, and run `aw serve` with Docker on it. That holds as many sessions as the server has memory for. This RFC covers what comes after: `aw serve` stays on one small cloud server, and each session's sandbox is a small virtual machine started by the cloud when needed and paid for by the second. The two talk over the owner's private network, so the gateway, which holds the model key, is never open to the internet.

Two services are compared. **AWS Lambda MicroVMs fits this shape and is tried first** (maintainer, 2026-12-26). Cloudflare Containers comes second, because `aw serve` cannot run there itself. Either is built only after its trial passes. Docker stays the default.

**What this RFC says about the two services comes from their documentation,** read on 2026-12-25 and 2026-12-26, but for what the trial on AWS showed. Cloudflare has not been tried.

## The setups

| | Where `aw serve` runs | Where sandboxes run | Good for | Status |
|---|---|---|---|---|
| **1. All local** | Your machine | Docker or Apple's containers, on it | Trying it, one person | Works today |
| **2. One cloud server** | A cloud server | Docker, on it | A team, a steady number of sessions | Works today: [the guide](../cloud-server.md) |
| **3. Cloud, growing** | A small cloud server | One virtual machine a session, in the same cloud | Many sessions, or a number that jumps | Built, still to be run on AWS: [the guide](../aws-lambda.md) |

Not covered: `aw serve` on your own machine with sandboxes in the cloud. The gateway would have to be reached from another network. It is kept as a feature request, [#77](https://github.com/agentfellows/agent-workspace/issues/77).

**Most owners should start with setup 2.** It needs nothing new, and a larger server is a simpler answer than setup 3 until one server is not enough.

## Motivation

- **Many sessions at once.** One server runs as many sandboxes as its memory holds. A cloud service adds a machine for each session.
- **Pay for what runs.** Sandboxes cost nothing when no session runs. The small server is still paid for.
- **A kernel for each session,** with no KVM or gVisor to set up ([RFC 0026](0026-a-kernel-of-their-own-on-linux.md)).

If we do nothing, owners who outgrow one server must run several and divide the sessions between them.

## What ties the sandbox to one machine today

| Today | Why it fails in setup 3 |
|---|---|
| The workspace, inputs, skills and command settings are folders of the host, mounted in the sandbox | There is no shared disk |
| The edge is a container on a network shared with the sandbox | The sandbox is on the cloud's network, not Docker's |
| Commands are started with `docker exec` | There is no Docker to ask |

ADR 0010, accepted on 2026-12-26, takes these assumptions out of `sandbox.Provider`. That change comes before the rest of this RFC.

## Design

### 1. The picture

```text
   people and applications
          │  HTTPS: the API, and the page to join a session
          ▼
┌───────────────────────── the owner's private network ─────────────────────────┐
│                                                                               │
│   a small server that stays on               one virtual machine a session    │
│  ┌──────────────────────────────┐           ┌──────────────────────────────┐  │
│  │ aw serve                     │  files,   │ aw-shim, then the agent      │  │
│  │   sessions, the record       │  commands │                              │  │
│  │                              │ ────────► │ /workspace /inputs /skills   │  │
│  │ gateway, on loopback only    │           │                              │  │
│  │   model key, budget, clock   │           │ holds a session token        │  │
│  │        ▲                     │           │ holds no key, no edge secret │  │
│  │        │ adds the edge secret│           │                              │  │
│  │ edge, one a session ◄────────┼───────────┼── the only way out           │  │
│  └────────┬─────────────────────┘           └──────────────────────────────┘  │
└───────────┼───────────────────────────────────────────────────────────────────┘
            ▼
   the model provider, and the hosts in network.allow
```

It is today's design with the sandbox moved off the server. The gateway and the edge stay where they are, and the same secrets protect them.

### 2. The way out

- **The edge stays on the `aw serve` machine,** one a session, outside the sandbox where the agent cannot reach it (ADR 0004). It listens on the private network, on ports of its own.
- **The gateway stays on loopback.** Only the edges reach it.
- **The network closes every other way out.** The sandbox can open connections to the edges and to nothing else. These are the cloud's own rules, set outside the sandbox.
- **A sandbox could try another session's edge,** since all of them are on one network. Today Docker prevents this by giving each session its own network. Here each edge must ask who is calling:
  - The model side already does: the gateway refuses any token but that session's.
  - The proxy side does not. **It gets a password of its own for each session,** put in the sandbox's proxy setting. `aw` makes it at random; no person sees or types it.

### 3. Files

- **In:** the provider packs the workspace, inputs, skills and command settings, and unpacks them in the sandbox before `setup` runs. Inputs, skills and command settings must be read-only to the agent there too.
- **Checkpoints:** the workspace is copied back while the session runs, 30 seconds after the last copy ended, and once more when the harness has exited and the agent's processes are stopped. A cloud may stop a machine without asking, so only what was copied back is safe.
- **Out:** each checkpoint replaces the workspace on the server, whole or not at all.
- **When the last copy fails,** the session ends as `error`, and says how old the workspace is. The agent may have done its work, but its owner does not have it.
- **An archive from a sandbox is hostile.** Unpacking refuses absolute paths, `..`, hard links, device files, and anything over 200,000 files or 4 GiB.
- **A link that leaves the workspace is kept as it is and never followed** on the server. Python's `venv` makes one to `/usr/bin/python3`, and refusing it would lose the work of every session that made one.

### 4. Commands and the terminal

`aw-shim` (RFC 0005) is already in the images and holds the terminal of a shared session. Here it is also the sandbox's first process: it takes files, starts commands, passes their output, and reports their exit codes. `aw serve` always calls the shim; the shim never calls `aw serve`.

The agent shares the machine with the shim:

- **The shim runs as root and the agent as another user,** so the agent can neither stop it nor speak as it. The agent's processes may gain no more rights.
- **The shim obeys one key.** Its port is open to the agent too, and it can run commands as root, so without a key the agent could become root by asking. `aw serve` makes the key and gives it as the first call, before anything of the session runs. The shim takes no other after that. No secret needs to be in the image.
- **A quiet command says it is alive** every 15 seconds. When nothing arrives for a minute, the sandbox is lost.

### 5. When something stops

| What stops | What happens |
|---|---|
| **The sandbox** | The session ends as `error`, with a reason that says the sandbox was lost. The workspace is as the last checkpoint left it. The record is complete, since it never was in the sandbox. It is not started again by itself: the agent's conversation is gone with the machine, and running a prompt twice may do its work twice |
| **`aw serve`** | Its sessions are lost, as today. When it starts again, it finds and ends the machines it left behind, so that they stop costing money. Surviving a restart is separate work |

There is one `aw serve`, and every model call passes through it. How many sessions one small server can carry is measured in the trial. Several `aw serve` sharing one record would need a server database, which [the architecture](../architecture.md) leaves for later.

### 6. What is enforced

A provider reports only what it holds, as every provider does. A session file it cannot honour is refused before anything starts, such as a time limit longer than the service allows. `session.created` records the provider.

## AWS Lambda MicroVMs: tried first

Not to be confused with Lambda functions, which stop after 15 minutes and do not fit.

| Part of the design | On AWS |
|---|---|
| The server | An EC2 machine in a private network (a VPC), with a disk that is kept |
| A sandbox | One MicroVM: [a virtual machine][aws-snap] of its own (Firecracker) |
| The way out | A [VPC connector][aws-net] sends the sandbox's traffic into the private network, where a security group allows the edges' ports and nothing else. One connector serves many sandboxes |
| Files, commands, terminal | The MicroVM's [HTTPS address][aws-net], with WebSockets and a token that AWS makes for one machine and port. A [private endpoint][aws-net] keeps this traffic off the internet |
| The agent has no AWS rights | [The role is optional][aws-sec], and none is given |
| Image | [Built by AWS][aws-img] from a Dockerfile, ARM64 or x86_64 |

What the owner has to know:

- **The default is open.** A MicroVM started without our connector [reaches the whole internet][aws-net]. The provider must always name the connector, check its rules before the first session, and refuse to start if they are wider than the design.
- **DNS is a way out that security groups do not close.** AWS says they [do not filter][aws-sg] traffic to its own DNS service, so an agent could hide data in lookups. The network must refuse them, with [DNS Firewall][aws-dns] or by other means. The trial must prove it.
- **The address of each MicroVM is public** even when we use the private endpoint. It answers only to a token, and only `aw serve` may make one.
- **8 hours is the longest** a MicroVM [can live][aws-quota]. A session with a longer limit is refused.
- **It suspends when quiet,** if so configured. Work by the agent is not traffic to its address, so [suspending by itself is turned off][aws-launch].
- **Copying is not instant.** Traffic through the address is [limited by machine size][aws-net]: 8 MB a second after the first 40 MB, for 1 processor and 2 GB. A 200 MB workspace takes about 20 seconds.
- **Images are snapshots of a running machine,** [shared by every sandbox][aws-snap] started from them. No secret may be in one; the token is given after start.
- **A shell is one of the ways in.** AWS offers [a shell connector][aws-net] for development. The provider must always name the HTTP one, and only that.
- **What is given at the start is small:** [4,096 characters][aws-launch]. Files go in afterwards, through the address.
- **How many:** [400 sandboxes of 2 GB at once][aws-quota] in a region by default, 1,024 in the larger ones, and 5 starts a second. New accounts get less, and AWS raises it on request: the trial's account has 8 GB in all, four sandboxes of 2 GB.

## Cloudflare Containers: second

Its closed network is the better of the two. A container can start [with no internet][cf-out], DNS included, and a program of ours outside it, a Worker, decides what passes. It can also [run commands][cf-api] with a terminal.

But it does not hold both halves:

- **`aw serve` cannot run there as it is.** A container's [disk is lost when it stops][cf-faq], and a host restart can stop it at any time. The record and the workspaces are files on a disk that must be kept.
- **So `aw serve` would be a server in another cloud.** Cloudflare can reach it with no port open to the internet, through a tunnel and [Workers VPC][cf-vpc]. That product is in beta. Every model call would cross between two clouds.
- **HTTPS is opened at the Worker,** unlike our edge, which passes it on unread. Tools in the sandbox must trust Cloudflare's certificate, and the owner's Worker can read that traffic.
- **Only HTTP and HTTPS** can leave, so `github.com:22` in `network.allow` is refused.

It is worth a trial if AWS fails, or for owners who already use Cloudflare and accept the split.

## Side by side

| Need | AWS Lambda MicroVMs | Cloudflare Containers |
|---|---|---|
| **`aw serve` in the same cloud** | Yes, on EC2 | **No** |
| **Private path to the gateway** | Yes, the owner's network | Through a tunnel, in beta |
| Closed network | Built by the owner from AWS's parts | Built in |
| A kernel a session | Yes | [Yes][cf-arch] |
| Longest session | 8 hours | [No fixed limit][cf-faq], but a host restart can end it |
| Commands and terminal | Through our shim | Built in |
| Files after a stop | Kept while suspended | Lost, unless a snapshot was made |
| Image | ARM64 or x86_64 | [`linux/amd64`][cf-arch] |
| Largest machine | [4 processors and 8 GB, up to 16 and 32 GB at peak][aws-img] | [8 processors, 24 GiB][cf-lim] by default limits |
| 1 processor and 2 GB for an hour, busy | about [$0.13][aws-price] | about [$0.09][cf-price] |

**About the cost:** worked out from the prices on their pages, AWS's from its example for ARM64 in US East. The server, disk, requests and data moved are left out. AWS charges for the processor while the agent waits for the model; Cloudflare charges only for processor time used, and needs a plan at $5 a month.

## The trials

Each trial is a few scripts in `bench/cloud-sandboxes/`, with every run's output kept. They use a real agent and an account where nothing else runs, and nothing is added to `internal/` until one passes.

**The AWS trial has two rounds** (maintainer, 2026-12-26):

1. **On one machine, free, with no AWS account.** This tests our scripts, not AWS. [floci][floci], an emulator of AWS, answers the calls that create and end a machine. It starts no machine and gives out no tokens, so a small stand-in of ours does both, with Docker as the machine.
2. **On AWS, once.** Only this round decides. In the first, Docker closes the network, so a pass says nothing about AWS's rules. And our stand-in is written from AWS's pages, so it repeats whatever we misread in them.

For the second round:

- **Everything is in one region, `us-east-1`,** and carries one label. The clean-up ends what the trial made and nothing else, then compares the account with a list taken before.
- **The server** is a small EC2 machine with no port open to the internet. The owner reaches it through AWS's Session Manager.
- **DNS is checked with a part of a domain we own,** handed to AWS, which logs every lookup that reaches it. The same lookup is first made from a place where it must arrive, so that an empty log means something.
- **The five checks in bold come first.** If one fails and no setting mends it, the round ends there.
- **The model** is DeepSeek, through OpenCode, with a key of its own that holds little credit.

| Check | Passes when |
|---|---|
| **Closed network** | From inside, as the agent's user and as root: other hosts, raw IP addresses, other ports, UDP, private ranges and the cloud's metadata address all fail. One exception, below the table |
| **DNS** | A lookup of a made-up name under a domain we own never reaches that domain's server |
| **Gateway not public** | From the internet, no address answers for the gateway or an edge |
| **Neighbours** | A sandbox cannot use another session's edge, on either side, nor reach another sandbox |
| **Stolen token** | The session token, used from outside the network or from another session's edge, is refused |
| **Metadata**, added in the second round | What the cloud's metadata address tells a sandbox holds no secret, or cannot be reached |
| Allowed hosts | `npm ci`, `pip install` and `git clone` work through `network.allow`, with the proxy's password |
| Model calls | The agent reaches the model through the gateway only, replies stream, and the budget stops it |
| Files | A 200 MB workspace goes in and comes back the same, with its modes and links |
| Lost machine | Killed during a run, the workspace is back at its last checkpoint |
| Long session | Two hours, with ten quiet minutes in it, is not stopped or suspended |
| Many at once | 50 sessions with one small `aw serve`: its memory, processor and delay per model call are measured |
| Time | Start to the agent's first model call is measured, beside Docker's |
| Clean end | After an end, a revoke and a killed `aw`, nothing is left running or charged |

A service that fails one of those in bold is not built. The others can be weighed.

**The exception** (maintainer, 2026-12-26): on AWS, a rule inside the sandbox shuts the metadata address, so it is shut to the agent's user but not to root.

- **Why it is needed.** Each MicroVM has a metadata address, `169.254.169.254`, and no setting was found that turns it off. With no role given to the sandbox, it holds no credentials. It does hold a value named `aws_instance-group-symmetric-key`, a different one in each sandbox, and no AWS page found says what it is for.
- **What is done.** Root in the machine sets a firewall rule before anything of the session runs. The agent's user can neither reach the address nor remove the rule, and its processes may gain no more rights.
- **What is left.** An agent that became root could remove the rule and read that value. Setting the rule also needs an image with all of Linux's capabilities, so root there can do more than before. The internet, DNS and other sandboxes stay shut to root, by rules outside the sandbox.
- **So:** never give a sandbox a role. Its credentials would be at that address.

## Build order

1. **Write the guide for setup 2.** Done: [running on one cloud server](../cloud-server.md).
2. **Change `sandbox.Provider` to match ADR 0010,** Docker behaving as before. Done on 2026-12-26, with `TestProvidersConform`, which every provider must pass.
3. **Run the AWS trial,** its scripts tried on one machine first. Record it here and choose. Try Cloudflare only if AWS fails or an owner needs it.
4. **Build the shared parts:** files, the edge's password, the shim's commands. Done on 2026-12-27.
5. **Build the provider.** Built on 2026-12-27, and checked on AWS on 2026-12-28. It is behind ADR 0010's conformance tests, with a script that sets up the private network, so that no owner has to get the rules right by hand.

## Alternatives considered

- **Several servers with Docker in one private network,** `aw serve` on one and sandboxes on the others. It works on any cloud, sends files to no new service, and uses the same shared parts. But the owner runs and pays for the servers, idle or not, and something must choose a server for each session. It is the best answer if neither service passes, or for owners on a cloud with no such service.
- **`aw serve` serverless as well.** The gateway holds live connections, the clock and the key, and the record is a SQLite file. All would need designing again, to save the cost of one small server.
- **`aw serve` local, sandboxes in the cloud.** Set aside by the maintainer; see [#77](https://github.com/agentfellows/agent-workspace/issues/77).
- **Fargate.** It also gives [each task its own virtual machine][fargate], inside the owner's network. How it compares with MicroVMs has not been looked into. It is the first to look at if the 8 hours or the copying speed is a problem.
- **E2B, Daytona and other sandbox services.** `aw serve` would again be in another cloud than the sandboxes.
- **A connector for each session,** in place of the edge's password. AWS makes network parts for each connector, and allows [1,000 of them][aws-quota-svc]. A password is quicker and works on every cloud.
- **No edge, only settings inside the sandbox.** The agent could change them (ADR 0004).

## Security considerations

- **The gateway is not on the internet.** This is the main gain of running both together. The API and the joining page are, as in setup 2, over TLS.
- **A mistake in the network's rules opens a sandbox** with nothing visibly wrong. Hence the script that sets them, the check before the first session, and the trial's closed-network checks.
- **The sandbox shares a private network with `aw serve`.** The rules must let it reach the edges' ports only, not the API or anything else the owner runs there. A network used for nothing else is best.
- **The cloud holds the sessions' files and the session token** while they run. The model key is never in a sandbox, but in this setup it is on a cloud server, as in setup 2.
- **The server's cloud rights** are to start, stop and reach these sandboxes, and nothing else. They never enter a sandbox or the record.
- **A runaway bill.** Each session's machine is ended with it, `aw serve` ends leftovers when it starts, and each machine is given the service's own time limit as a last resort.

## Open questions

- **AWS:** what is the metadata address's `aws_instance-group-symmetric-key` for? To ask AWS before setup 3 is built.
- **AWS:** do lookups from a sandbox go through the owner's network, where DNS Firewall can refuse them, or another way?
- **The edge's password:** which tools ignore a password in the proxy setting? `npm`, `pip` and `git` are in the trial.
- **Checkpoints:** every one sends the whole workspace. Is sending only what changed worth its complexity?
- **Images:** who builds and stores them for each service? RFC 0024 plans published images, which this would use.
- **Warm sessions** ([RFC 0032](0032-warm-sessions.md)) work: a later turn's inputs and skills are copied in before it starts. Could suspending the machine between turns make them cheap?

## Implementation status

Setups 1 and 2 work today. Setup 3 is built (2026-12-27) as `--sandbox lambda`, and passed its check on AWS on 2026-12-28:

| Part | Where |
|---|---|
| Files, packed and unpacked | `internal/archive` |
| The link: files and commands, both ends | `internal/remote`, `aw-shim serve` |
| The edge's password | `internal/edge` |
| Checkpoints, the last copy, the edge outside the sandbox | `internal/sandbox/remote.go` |
| The provider, its check of the network and its clean-up of leftovers | `internal/sandbox/lambda.go` |
| The private network, the server and the images | `deploy/aws` |

`deploy/aws/test-local.sh` rehearses it all on one machine: the conformance test, two agents at once, and an `aw serve` that is killed. That says nothing of AWS's network. So the same two programs, `TestProvidersConform` and `deploy/aws/rehearse`, are run on the server `deploy/aws` makes.

**On AWS, 2026-12-28,** in `us-east-1`, both passed. Then, with Claude Code and a stand-in for the model: four sessions ran at once, which is all a new account's 8 GB holds, and a fifth ended with AWS's own message about the limit. A shared session took what was typed, and its machine was gone 5 seconds after it was revoked. The check found one fault, in `setup.sh check`: run in a new server's first minute, it never ended.

**AWS is driven through its command line,** as Docker is (ADR 0005): the trial proved these very commands, and AWS's library would be a large new dependency for six calls.

**A session longer than 7 hours 30 minutes is refused** before anything starts. The machine lives 8 hours at most, and half an hour is kept for set-up commands and the last copy.

**Left out:** a terminal for `aw run` in such a sandbox. Headless and shared sessions work.

The trial's first round, on one machine, passed on 2026-12-26: [`bench/cloud-sandboxes`](../../bench/cloud-sandboxes/README.md). It tested the scripts, not AWS. The second, on AWS, was run the same day: all the checks in bold pass there, with the exception under "The trials", and so does a 45-minute session. Still to run: two hours, 50 at once and a real model.

[floci]: https://github.com/floci-io/floci/blob/main/docs/services/lambda-microvms.md
[aws-net]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-networking.html
[aws-launch]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-launching.html
[aws-img]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-images.html
[aws-snap]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-images-snapshots.html
[aws-sec]: https://docs.aws.amazon.com/lambda/latest/dg/microvms-security.html
[aws-quota]: https://docs.aws.amazon.com/lambda/latest/dg/gettingstarted-limits.html
[aws-quota-svc]: https://docs.aws.amazon.com/general/latest/gr/lambda-service.html
[aws-price]: https://aws.amazon.com/lambda/pricing/
[aws-sg]: https://docs.aws.amazon.com/vpc/latest/userguide/vpc-security-groups.html
[aws-dns]: https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/resolver-dns-firewall.html
[cf-arch]: https://developers.cloudflare.com/containers/concepts/architecture/
[cf-faq]: https://developers.cloudflare.com/containers/faq/
[cf-out]: https://developers.cloudflare.com/containers/configuration/outbound-traffic/
[cf-api]: https://developers.cloudflare.com/containers/api/durable-object-container/
[cf-lim]: https://developers.cloudflare.com/containers/platform-details/limits/
[cf-price]: https://developers.cloudflare.com/containers/pricing/
[cf-vpc]: https://developers.cloudflare.com/workers-vpc/
[fargate]: https://docs.aws.amazon.com/AmazonECS/latest/developerguide/fargate-security-considerations.html
