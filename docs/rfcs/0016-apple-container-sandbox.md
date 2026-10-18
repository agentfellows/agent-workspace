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

## Choices

- **Go, not Rust.** [ADR 0013](../decisions/0013-rust-for-new-components.md) writes new components in Rust. A provider is not a component: it is an implementation of `sandbox.Provider`, called in process by the session code, which is Go.
- **The CLI, not the Swift framework.** Like the Docker provider, it drives the command line tool, whose interface Apple froze for 1.x. The framework would need Swift and a bridge.
- **Packet filter, not a separate firewall on the Mac.** A rule on the Mac (`pf`) needs root on the Mac. Inside the sandbox's own VM it needs nothing of the person running agent-workspace.

## Left open

- Images that are not agent-workspace's need `iptables` and an unprivileged user; a later step could carry the filter in a small static helper instead.
- The relay listens on every address of the Mac. It answers only the edge, but with macOS's application firewall on, macOS may ask once whether `aw` may accept connections.
- ADR 0010's other points (the workspace as a host folder, the gateway as a host address) hold for this provider as they do for Docker; a hosted provider is where they would matter.
