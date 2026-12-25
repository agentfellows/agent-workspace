# RFC 0017: A virtual machine of our own, with nothing else to install

- **Status:** Accepted · not started
- **Created:** 2026-10-23
- **Component:** `internal/sandbox`, `internal/edge`, `cmd/aw-vm` (new, Rust), `images/vm` (new)
- **Related:** [RFC 0016](0016-apple-container-sandbox.md) (a sandbox in Apple's containers), [RFC 0006](0006-sandbox-network-policy.md) (the network policy and the edge), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0010](../decisions/0010-sandbox-interface-free-of-docker-assumptions.md), [ADR 0013](../decisions/0013-rust-for-new-components.md)

> **Language to be decided again (2026-12-25).** This RFC writes `aw-vm` in Rust, following ADR 0013. [ADR 0014](../decisions/0014-stay-with-go.md) keeps Agent Workspace in Go, so choose the language of `aw-vm` before building it.

## Summary

`--sandbox=vm` runs each session in a small virtual machine that agent-workspace starts itself, through Apple's Virtualization framework on a Mac. Nothing needs installing beyond macOS: no Docker, no `container` tool. The VM has no network of its own. Its only way out is a connection that agent-workspace hands to the edge, so it cannot reach the Mac, and the lock script and the relay of RFC 0016 are no longer needed. Two changes to the edge come with it, for every provider: the allow list can change while a session runs, and the TLS name check RFC 0006 left unbuilt. The idea comes from matchlock (github.com/jingkaihe/matchlock, MIT), which runs agents in microVMs this way; this RFC takes its ideas, not its code.

## Motivation

RFC 0016 gave each session its own kernel without Docker, through Apple's `container` tool. It works, and it costs the person running agent-workspace:

- **Two installs and a start:** `brew install container`, `container system start`, and macOS 26.
- **About 1 GB of memory per idle session** (RFC 0016's measurements), sized by the tool, not by us.
- **A network that reaches the Mac.** Apple's host-only network answers on the Mac's own address, so RFC 0016 runs a lock script as root in every sandbox, keeps `CAP_NET_ADMIN` for it, needs `iptables` and an unprivileged user in every image, and opens a relay on every address of the Mac, which macOS's firewall may ask about.

An application that hands agent-workspace to people on their own Macs wants none of that: download, run, done. Apple's Virtualization framework, which the `container` tool is built on, is part of macOS 11 and later. Driving it ourselves removes the installs and lets us decide the network, memory and files.

## Design

### 1. Two programs

```text
 aw (Go)                         aw-vm (Rust), one per session, signed with
  sandbox provider "vm" ──────►  the virtualization entitlement
   │   control: Unix socket        │
   │                               ├─ Linux kernel + init  (images/vm)
   │                               ├─ root filesystem      (virtio-fs, read only)
   │                               ├─ /workspace           (virtio-fs, the host folder)
   │                               ├─ commands, readiness  (vsock)
   │                               └─ network: frames ──► user-space stack ──► edge
   ▼
  aw edge (on the Mac) ──► gateway, allowed hosts
```

- **`aw-vm`** is a new Rust program ([ADR 0013](../decisions/0013-rust-for-new-components.md)) that owns one VM: it starts it, runs commands in it, and stops it. It calls the framework through the `objc2-virtualization` crate. The Go provider drives it over a Unix socket, as the Docker and Apple providers drive their command line tools.
- **Why a separate program:** macOS lets a program start VMs only if it is signed with the entitlement `com.apple.security.virtualization`. Keeping that on a small program, not on `aw`, gives the permission to the least code. A crash in a VM never takes `aw` down.
- **Signing:** `make aw-vm` signs it ad hoc (`codesign -s -`) with the entitlement. Step 1 checks first that macOS accepts this with no paid Apple developer membership. If it does not, the provider still works on a developer's own Mac, signed there, and packaging for others waits for a signed release (maintainer, 2026-10-23).

### 2. What the VM boots

- **A kernel and an init of our own,** built in `images/vm`: a small Linux kernel with virtio-fs, vsock and virtio-net, and an init that mounts the filesystems, starts a vsock listener for commands, and reports ready. Both ship with `aw`, a few megabytes.
- **The root filesystem comes from the same OCI images** the other providers use (`images/`), unpacked once into a folder on the Mac and shared read-only with virtio-fs. Writes inside the VM go to a memory-backed overlay that disappears with the session.
- **The workspace** is the session's host folder, shared read-write with virtio-fs, as ADR 0010 describes for every provider.
- **Commands and readiness** go over vsock (a socket between the Mac and its VM with no network involved). There is no SSH and no control traffic on the network.
- **Memory and CPUs:** 2 CPUs and 1 GB by default, with a balloon device so the VM returns memory it does not use. The manifest may set them later; RFC 0001 has no field for it yet.

### 3. The network: one way out, through the edge

The VM's only network device is a file-handle attachment: its Ethernet frames go to `aw-vm` and nowhere else. `aw-vm` runs a small user-space network stack (`smoltcp`) with one rule: a TCP connection to the edge's two ports, the model forwarder and the allow-list proxy, is passed to `aw edge` over a Unix socket on the Mac. Everything else is dropped and counted as `network.blocked`. DNS inside the VM answers only the edge's name.

What this removes:

| RFC 0016 needed | Why it is gone |
|---|---|
| A lock script as root, `CAP_NET_ADMIN`, `iptables` in every image | The VM has no route anywhere; there is nothing to lock |
| An unprivileged user in every image | Still wise, no longer what keeps the network shut |
| A relay on every address of the Mac | `aw edge` listens on a Unix socket only `aw-vm` reaches |
| An edge VM on NAT | The edge is a process on the Mac, running our code only |

The edge keeps RFC 0006's checks: allowed names only, no IP literals, and the resolved address checked at connect time, so an allowed name that points at the Mac, the local network or a cloud metadata address is refused.

### 4. The allow list can change during a session

Today the edge reads its allow list once, at start. A session sometimes needs a host it did not ask for: the owner approves "may reach api.github.com" and the session should not restart for it.

- **`PUT /v1/sessions/{id}/network`** with the new `allow` list and `egress` mode. Only the session's owner, through the API, may call it; nothing inside the sandbox can.
- The edge already sends its network report to the gateway every 10 seconds. The gateway's answer carries the session's current allow list and its version, so the edge learns of a change within that interval, with no new connection; step 4 decides whether that is soon enough or the edge should ask more often. The edge applies the new list to new connections, and closes open connections to a host taken off it.
- **`network.policy_changed`** is recorded in the ledger with the old and new lists.
- This is in the edge, so it works for every provider: Docker, Apple's containers and this one.

### 5. The TLS name check, and room for reading inside HTTPS

- **The SNI check** (RFC 0006 section 3, not built): after a `CONNECT` to an allowed host, the edge reads the TLS ClientHello and refuses the connection if the name in it is not the host asked for, recorded as `network.blocked` with reason `sni_mismatch`. This stops a harness from tunnelling to one host while naming another.
- **Reading inside HTTPS** is not built here. It is how a later RFC could swap a placeholder for a credential at the edge, so the harness never holds it (matchlock's idea). That needs a certificate authority made for each session, its certificate trusted inside the VM and its key held only in the edge's memory. This RFC leaves a place for that certificate in the VM's trust store and decides nothing more.

## Alternatives considered

- **Keep only RFC 0016's provider.** It stays: this one is added beside it, and neither replaces the other until both are measured. RFC 0016 is the better choice where the `container` tool is already installed and many sessions run at once.
- **The framework from Go, in `aw` itself** (`Code-Hex/vz`, as matchlock does). It needs cgo and puts the entitlement on all of `aw`. A separate Rust program keeps the permission small and follows ADR 0013.
- **A Swift helper.** Swift is Apple's own language for the framework, but it would be a third language in the project.
- **libkrun** (behind `krunvm` and Podman's `krun`). A capable VM library on Apple's lower-level Hypervisor framework, but it is another install, which is what this RFC removes.
- **Using matchlock itself.** It is experimental, its own product with its own API, and holds credentials differently from agent-workspace. Its design is the useful part.
- **A disk image for the root filesystem** instead of a shared folder. Faster for many small files, but making an ext4 image on macOS needs tools macOS does not have. It stays an open question, measured in step 2.

## Security considerations

- **Escaping the VM** needs a flaw in Apple's hypervisor or its virtio devices, as with RFC 0016. The kernel inside is ours, small, and holds nothing secret.
- **The network** has no path out but the edge: no NAT, no host-only network, no route to the Mac. Turning off a filter cannot open one, because there is no filter.
- **Shared folders:** the root filesystem is shared read-only; the workspace is the only writable share, as with every provider. The init mounts nothing else.
- **vsock:** the init listens for commands from the Mac. Nothing in the VM can open a connection to the Mac over vsock except to `aw-vm`'s readiness port, which accepts one message.
- **`aw-vm` holds the virtualization entitlement.** It is small, takes commands only from `aw` over a Unix socket in a mode 700 folder, and starts only the kernel and image it is given.
- **Changing the allow list** is the owner's alone, through the API, recorded with both lists. The harness cannot reach the gateway's API: it reaches only the model forwarder.
- **The model key** never enters the VM; the gateway holds it, as ADR 0004 requires.

## Steps

Each step ends with a check, not a date.

1. **Boot.** `aw-vm` boots the kernel and init, runs a command over vsock and stops. Exit: on a Mac without Docker or the `container` tool, `aw-vm` signed ad hoc runs `echo` in a VM; and we know whether ad-hoc signing is enough.
2. **The provider.** `--sandbox=vm` with the images and the workspace. Exit: a headless session with pi and a local model writes a file in its workspace and ends, with nothing left behind; the root filesystem's form is decided by measurement.
3. **The network.** The user-space stack and the edge on the Mac, with the SNI check. Exit: RFC 0016's reachability checks pass (the gateway reached; the internet, a host not allowed and every address of the Mac refused) with an image that has neither `iptables` nor a lock script, and a tunnel naming another host is refused.
4. **The allow list during a session.** Exit: a test adds a host mid-session and reaches it, removes it and is refused, for the Docker, Apple and vm providers, with `network.policy_changed` in the ledger.
5. **Measured.** `TestCompareProviders` runs Docker, Apple and vm. Exit: the table in this RFC, as RFC 0016 has, including memory per session.

## Decided, and left to the steps

- **The name is `vm`** (maintainer, 2026-10-23), so a Linux provider can use it later with Firecracker.
- **Signing:** built and tested on the maintainer's own Mac for now. If ad-hoc signing is not enough for a Mac that did not build `aw-vm` (step 1), packaging for others waits for a paid Apple developer membership (maintainer, 2026-10-23).
- **The root filesystem,** a shared folder or a disk image, is decided by measurement in step 2.
- **Intel Macs:** the framework supports them, but the images are built for Apple silicon first.

## Implementation status

Not started.
