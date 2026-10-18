# RFC 0016: A sandbox in Apple's containers

- **Status:** Accepted · implemented
- **Created:** 2026-10-19
- **Component:** `internal/sandbox`, `images/`, `Makefile`
- **Related:** [ADR 0005](../decisions/0005-docker-cli-sandbox-for-m0.md) (Docker for M0), [ADR 0010](../decisions/0010-sandbox-interface-free-of-docker-assumptions.md) (the interface free of Docker's assumptions), [RFC 0006](0006-sandbox-network-policy.md) (the network policy and the edge)

## Summary

`--sandbox=apple` runs a session in Apple's containers, the `container` tool that ships with macOS 26 on Apple silicon, in which every container is its own lightweight virtual machine. It keeps every promise the Docker provider makes: the harness sees only its workspace, reaches the network only through its edge, and never holds the model key. It needs no Docker. On a Mac it isolates more than Docker Desktop does, which runs every container in one shared Linux machine.

## Why

On a Mac, the Docker provider needs Docker Desktop, a separate install with its own licence. Apple's tool is built on the system's own Virtualization framework, reached 1.0 in June 2026, and gives each container its own kernel. An application that runs agent-workspace on a person's Mac can then ask for nothing but macOS.

## How it works

The layout is Docker's, from RFC 0006: per session, a network only the sandbox and its edge join, the sandbox on it alone, and the edge on it and on the default network, which is its only way out. The harness's model calls and its proxy both point at the edge.

```text
 Mac: aw ── gateway on 127.0.0.1 ◄── relay (answers only the edge)
                                          ▲
 default network (NAT) ─────────────── edge VM ──► allowed hosts
                                          │
 aw-net-<session> (host-only) ──────── sandbox VM: harness, /workspace
                                       kernel: send only to the edge
```

Apple's tool differs from Docker in two ways, and the provider makes up for both.

1. **A private network reaches the Mac.** Apple has two network modes, NAT and host-only, and `--internal` is host-only: no route to the internet, but the Mac answers on its address there, so any service on the Mac listening on all addresses was reachable from the sandbox, over IPv4 and over IPv6. Docker's internal network reaches neither. So before the harness starts, the provider runs a short script in the sandbox as root: the kernel's packet filter sends IPv4 only to the edge's address and IPv6 not at all, and setuid and setgid programs lose their bit. The sandbox keeps one capability, `CAP_NET_ADMIN`, for that script. The harness runs as the image's own unprivileged user, which has no capabilities and is refused when it tries to change the filter; an image that runs as root is refused, as it could undo the filter. Routes alone were tried first and were not enough: they closed IPv4, but IPv6 configures itself again, and `/proc/sys` is read only, so IPv6 cannot be switched off.
2. **A container cannot reach the Mac's loopback,** where the gateway listens. Docker Desktop forwards `host.docker.internal` for this; Apple's tool has no such address. So the provider opens a relay on the Mac, on every address, because the address the containers see the Mac at exists only while one runs. It answers one peer, the edge's address on the default network, and closes every other connection at once.

Apple's containers have no names for each other unless the owner creates a DNS domain with `sudo`, so the sandbox reaches its edge by address. Its images are kept apart from Docker's: `make image-apple` builds the same images with Apple's own builder.

## What it needs

- macOS 26 on Apple silicon, Apple's tool (`brew install container`) and `container system start`.
- Images with an unprivileged `USER` and `iptables`. The images in `images/` have both; Debian's `iptables` package was added to them for this.

## Checks

`go test ./internal/sandbox` covers the names (lowercase, which Apple's tool requires), reading the edge's addresses, the lock script, and the relay answering only its peer. `AW_TEST_APPLE=1 go test ./internal/sandbox -run TestAppleSandboxEndToEnd` creates a real sandbox and checks that the harness reaches the gateway through the edge and its secret; that it reaches neither the internet past the edge, nor a host the policy does not allow through it, nor a service on every address of the Mac at either of its addresses; that its user cannot change the filter; that the workspace is writable; and that nothing is left after `Remove`. With the lock script made to do nothing, the test fails on reaching the Mac, as it should.

On 2026-10-19 a headless session with pi and a local model, `aw run --sandbox=apple`, wrote a file in its workspace and ended; its ledger has no `policy.unenforced`, and no container or network was left.

## Measured against Docker

`AW_BENCH=docker,apple go test ./internal/sandbox -run TestCompareProviders -v` times the same steps in each provider, through the same code sessions use, with the providers taking turns each round. On 2026-10-19, on the maintainer's Mac (Apple silicon, macOS 26.5.1, Docker Desktop 29.7.2 with about ten other containers running), 5 rounds with the pi image, medians, lowest to highest in brackets:

| Step | Docker | Apple |
|---|---|---|
| Start a sandbox: network, edge, sandbox | 0.28 s (0.26 to 0.38) | 1.67 s (1.57 to 1.74) |
| Run a command in it, median of 20 | 37 ms (35 to 40) | 61 ms (52 to 63) |
| A call through the edge to the gateway, mean of 20 | 3.4 ms (3.2 to 4.9) | 5.1 ms (4.9 to 6.0) |
| Write 200 MB to the workspace | 0.12 s (0.09 to 0.12) | 0.17 s (0.15 to 0.23) |
| Write 200 MB inside the sandbox | 0.07 s (0.05 to 0.13) | 0.11 s (0.09 to 0.12) |
| Create 5,000 small files in the workspace | 0.93 s (0.91 to 1.01) | 1.28 s (0.90 to 1.52) |
| CPU work in Node | 0.31 s (0.30 to 0.34) | 0.31 s (0.30 to 0.34) |
| Remove the sandbox | 0.37 s (0.34 to 0.43) | 0.53 s (0.45 to 3.52) |
| Memory of the session, idle | 9 MB (7 to 17) | 1,013 MB (990 to 1,016) |
| Memory of the session, after the work | 22 MB (20 to 36) | 1,883 MB (1,560 to 2,035) |

Docker Desktop's shared VM held about 4,750 MB the whole time, sessions or not; Apple's tool holds no VM between sessions.

Apple costs about 1.4 s more to start a session, 24 ms more per command and 2 ms more per model call; compute is the same and file work close. The memory figures count differently: for Docker, what Docker counts for the session's two containers inside its always-running VM; for Apple, the resident memory of the session's two VMs, their kernels and file cache included. With one or two sessions at a time Apple uses less memory in all; from about four at once, Docker's shared VM costs less. In return each Apple session has a kernel of its own.

## Choices

- **Go, not Rust.** [ADR 0013](../decisions/0013-rust-for-new-components.md) writes new components in Rust. A provider is not a component: it is an implementation of `sandbox.Provider`, called in process by the session code, which is Go.
- **The CLI, not the Swift framework.** Like the Docker provider, it drives the command line tool, whose interface Apple froze for 1.x. The framework would need Swift and a bridge.
- **Packet filter, not a separate firewall on the Mac.** A rule on the Mac (`pf`) needs root on the Mac. Inside the sandbox's own VM it needs nothing of the person running agent-workspace.

## Left open

- Images that are not agent-workspace's need `iptables` and an unprivileged user; a later step could carry the filter in a small static helper instead.
- The relay listens on every address of the Mac. It answers only the edge, but with macOS's application firewall on, macOS may ask once whether `aw` may accept connections.
- ADR 0010's other points (the workspace as a host folder, the gateway as a host address) hold for this provider as they do for Docker; a hosted provider is where they would matter.
