# RFC 0026: Sandboxes with a kernel of their own on Linux

- **Status:** Accepted · steps 1 and 2 built
- **Created:** 2026-12-12
- **Component:** `internal/sandbox`, `cmd/aw`
- **Related:** [RFC 0006](0006-sandbox-network-policy.md) (the network policy and the edge), [RFC 0016](0016-apple-container-sandbox.md), [RFC 0017](0017-virtual-machine-sandbox.md), [ADR 0005](../decisions/0005-docker-cli-sandbox-for-m0.md), [ADR 0010](../decisions/0010-sandbox-interface-free-of-docker-assumptions.md)

## Summary

On Linux, the Docker provider can run each session's container under another runtime: Kata Containers, which gives each one a small virtual machine with a kernel of its own, or gVisor, which gives each one a kernel in user space. `aw serve --docker-runtime kata` or `--docker-runtime runsc` chooses it. Everything else about the provider stays as it is: the images, the edge, the network, the workspace and the commands. A session records which runtime it ran under.

## Motivation

The Docker provider gives a session its own filesystem and network, and the host's kernel. An agent runs code it wrote or read, and a flaw in the kernel is a way out of every container on the host. On a Mac, RFC 0016 and RFC 0017 give each session a kernel of its own. On Linux, where most servers are, there is none yet.

Docker already runs a container under another runtime when asked, with `docker run --runtime`. Kata and gVisor both install as such runtimes, and keep Docker's commands, images and networks. So a kernel of its own on Linux needs little more than choosing the runtime, checking it is there, and recording it.

## Design

### 1. Choosing the runtime

- **`aw serve --docker-runtime NAME`,** and `AW_DOCKER_RUNTIME`. Empty is Docker's default, `runc`, as now.
- **`kata`** names Kata Containers' runtime as Docker registers it. It needs hardware virtualisation (KVM): a bare-metal machine has it, and a cloud's virtual machine has it only where the cloud allows nested virtualisation.
- **`runsc`** names gVisor's runtime. It needs no KVM.
- **Any other name** Docker knows is passed as it is, for a runtime registered under a name of the operator's own.

### 2. Checked when the service starts

`aw serve` asks Docker which runtimes it has (`docker info`) and refuses to start when the one named is not among them, saying how to install it. For `kata`, it also checks that `/dev/kvm` can be opened, and refuses with that reason when it cannot.

### 3. What runs under it

- **The session's container** runs under the runtime chosen.
- **The edge container** runs under Docker's default runtime. It runs agent-workspace's own code, reaches the outside network for the session, and holds no key but the session's own (question 1).
- **Mounts** stay as they are: the workspace read-write, the inputs and skills read-only. Kata shares them into its virtual machine with virtio-fs; gVisor through its own file server.
- **The network** stays as RFC 0006 has it: the session's container on an internal network whose only way out is the edge. Both runtimes take part in Docker's networks.

### 4. Recorded

The ledger's `session.created` event, which already names the sandbox, records `sandbox_runtime`: `runc`, `kata`, `runsc`, or the name given. An application can then show, and check, which sessions ran with a kernel of their own.

## Alternatives considered

- **Firecracker, called directly,** as the `vm` provider of RFC 0017 on Linux. It starts faster than Kata and is what hosted sandbox services use. But it needs its own images, network and file sharing, which Docker gives here for free. It stays the way to go when starting time needs it.
- **gVisor first.** It runs anywhere, with no KVM. Its kernel in user space is shared by no other session, but it is less apart than a virtual machine. Here it is the choice where KVM is missing.
- **A Kubernetes provider, a Pod per session under a RuntimeClass.** It is how a cluster runs sandboxes without the privileged Docker an application's chart needs today. It is a provider of its own, with its own RFC; this one is its first half, the runtime.

## Security considerations

- **Escaping a session** needs a flaw in the runtime: Kata's hypervisor and its virtual devices, or gVisor's kernel in user space. Both are smaller than the host's kernel.
- **The edge stays under the default runtime,** sharing the host's kernel. It runs only agent-workspace's code, and nothing in the session can run code in it.
- **A runtime named but missing** refuses the service; it never falls back to `runc` without saying so.
- **The model key** never enters the sandbox, under any runtime, as [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md) requires.

## Decided

Accepted on 2026-12-12, each question as recommended:

1. **The edge stays under Docker's default runtime** for now; step 2 measures what running it under the session's runtime would cost.
2. **No default runtime.** The operator chooses one with `--docker-runtime`, and each session records it.

## Steps

1. **The runtime.** `--docker-runtime`, the check at start, and `sandbox_runtime` in the ledger. Exit: a headless session runs under `runsc` on a CI runner and under `kata` on a machine with KVM, writes a file in its workspace, reaches the gateway and no other host, and records its runtime.
2. **Measured.** `TestCompareProviders` runs `runc`, `runsc` and `kata`. Exit: a table of starting time and memory for each session, as RFC 0016 has.
3. **Documented.** The README and `docs/` say how to install each runtime and choose it.

## Measured

Step 2, on 2026-12-12: `TestCompareProviders` with `AW_BENCH=docker,docker:runsc,docker:kata`, 3 rounds, the `pi` image, run by CI's `measure-runtimes` job (`gh workflow run ci -f measure=true`). The machine is a CI runner: a cloud virtual machine with 2 processors, Ubuntu, gVisor from its package repository, Kata Containers 4.4.0 (its Rust runtime) with KVM through nested virtualisation. Kata pays for that nesting, so its numbers are worse here than on a machine with KVM of its own. Medians:

| Step | runc | runsc (gVisor) | kata |
|---|---|---|---|
| Start a sandbox: network, edge, sandbox (s) | 0.38 | 0.30 | 4.90 |
| Run a command in it (ms) | 35 | 28 | 44 |
| A call through the edge to the gateway (ms) | 6.0 | 14.3 | 39.6 |
| Write 200 MB to the workspace (s) | 0.16 | 0.20 | 1.78 |
| Write 200 MB inside the sandbox (s) | 0.16 | 0.06 | 1.80 |
| Create 5,000 small files in the workspace (s) | 0.06 | 0.22 | 2.35 |
| CPU work in Node (s) | 0.32 | 0.34 | 0.50 |
| Remove the sandbox (s) | 0.39 | 0.34 | 0.62 |
| Memory of the session, idle (MB) | 5 | 18 | 342 |
| Memory of the session, after the work (MB) | 27 | 49 | 1,316 |

Memory is what Docker counts for the session's two containers, and for Kata also the resident memory of the hypervisor it started; after the work it includes the files the guest kernel keeps in memory.

What it says:

- **gVisor costs little.** It starts as fast as runc, runs code at the same speed, and costs about 12 MB more a session idle. It is slower where the sandbox talks to the outside: a call through the edge takes about twice as long, and many small files in the workspace about four times. For agents, which wait on the model far longer than either, that is small.
- **Kata costs a virtual machine.** On this machine, nearly 5 seconds to start, about 340 MB a session idle, and file writes about ten times slower. It is the strongest separation, and it is for machines with KVM of their own, where it starts faster and writes faster than here.
- **The edge stays under runc** (question 1): under Kata it would be a second virtual machine for each session, another 340 MB or so idle.
- **On a cloud virtual machine, choose runsc;** on bare metal, or a machine with KVM of its own, choose kata where the strongest separation is worth its memory.

## Implementation status

Step 1 built on 2026-12-12: `aw serve --docker-runtime` and `AW_DOCKER_RUNTIME`; the check at start (`internal/sandbox/runtime.go`); `sandbox_runtime` on `session.created`; the edge under Docker's default. Tested by unit tests of the check, and by `TestASessionUnderARuntime`, which CI's `sandbox-runtime` job runs under gVisor: the kernel is not the host's, the workspace is written, the gateway is reached through the edge, and another host is refused. Kata is not run in CI, which may have no KVM. `TestCompareProviders` takes `docker:RUNTIME`. Step 2 built the same day: on Linux the comparison counts Kata's hypervisor memory, and CI's `measure-runtimes` job, started by hand, installs gVisor, and Kata where the runner has KVM, and writes the table to its summary; the table is above.
