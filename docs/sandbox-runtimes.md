# A kernel of their own on Linux

The Docker sandbox gives each session its own filesystem and network, and shares the host's kernel. An agent runs code it wrote or read, and a flaw in the kernel would be a way out of every container on the host. On Linux, Docker can run each session's container under another runtime, which gives it a kernel of its own ([RFC 0026](rfcs/0026-a-kernel-of-their-own-on-linux.md)).

| Runtime | What a session gets | Needs |
|---|---|---|
| `runc`, Docker's default | The host's kernel | Nothing |
| `kata` ([Kata Containers](https://katacontainers.io)) | A small virtual machine with its own kernel | Hardware virtualisation: `/dev/kvm` |
| `runsc` ([gVisor](https://gvisor.dev)) | A kernel in user space, its own | Nothing more than Docker |

Choose `kata` where the machine has KVM, such as bare metal or a cloud machine that allows nested virtualisation. Choose `runsc` where it does not.

What each costs, measured on a cloud virtual machine with 2 processors ([RFC 0026](rfcs/0026-a-kernel-of-their-own-on-linux.md#measured) has the whole table):

| | runc | runsc | kata |
|---|---|---|---|
| Start a sandbox | 0.4 s | 0.3 s | 4.9 s |
| A call through the edge | 6 ms | 14 ms | 40 ms |
| Memory of a session, idle | 5 MB | 18 MB | 342 MB |

On a cloud virtual machine gVisor costs little and Kata a whole virtual machine a session; on a machine with KVM of its own, Kata starts and writes faster than this.

## Install and choose one

Install the runtime and register it in Docker's `daemon.json`, as its own guide says. For gVisor:

```sh
sudo apt-get install runsc     # from gVisor's own package repository
sudo runsc install             # registers it with Docker as runsc
sudo systemctl restart docker
docker info --format '{{json .Runtimes}}'
```

Then name it:

```sh
aw serve --docker-runtime runsc
```

`AW_DOCKER_RUNTIME` sets the same. The name is the one registered in `daemon.json`.

## What it checks

- **When `aw serve` starts,** it asks Docker for its runtimes and refuses to start when the one named is missing, listing the ones Docker has.
- **For Kata,** it also refuses when `/dev/kvm` cannot be opened.
- It never falls back to `runc` in silence.
- `--docker-runtime` goes with `--sandbox docker` only.

## What runs under it

- **The session's container** runs under the runtime named. The images, the workspace, the inputs and the skills are as they are under `runc`.
- **The edge** runs under Docker's default runtime. It runs only agent-workspace's own code, and nothing in the session can run code in it.
- **The network** is as [edge.md](edge.md) shows: the session's only way out is its edge.

## What is recorded

`session.created` records `sandbox_runtime`: `runc`, `kata`, `runsc`, or the name given. An application can show, and check, which sessions ran with a kernel of their own.

## Measuring them

`AW_BENCH=docker,docker:runsc,docker:kata go test ./internal/sandbox -run TestCompareProviders -v` times the same steps under each runtime, and prints a table.
