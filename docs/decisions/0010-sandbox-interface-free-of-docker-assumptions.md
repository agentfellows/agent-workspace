# ADR 0010: Keep the sandbox interface free of Docker's assumptions

- **Status:** Accepted (2026-12-26)
- **Date:** 2026-10-04

## Context

Docker is the M0 sandbox ([ADR 0005](0005-docker-cli-sandbox-for-m0.md)), and it sits behind
the `sandbox.Provider` interface. No package outside `internal/sandbox` mentions Docker. A
microVM provider and a hosted provider are both expected later (ADR 0005,
[RFC 0006 §10](../rfcs/0006-sandbox-network-policy.md)).

The interface is not yet neutral, though. Four things in it are shaped by how a local
container works:

1. **The workspace is a host directory.** `Spec.HostDir` is "the prepared workspace on the
   host, mounted at /workspace". A microVM or a hosted sandbox usually cannot bind-mount a
   directory from the control plane's machine.
2. **The gateway is a host address.** `Spec.GatewayHostPort` is where the gateway listens on
   the control plane's machine, and the provider rewrites it (`host.docker.internal`). That
   assumes the sandbox can route to that machine.
3. **Providers set the model provider's environment.** Both `docker.go` and `none.go` set
   `ANTHROPIC_BASE_URL`. The architecture says `internal/sandbox` must not know about models,
   and a second wire format would need a second variable in every provider.
4. **The network design is written as a Docker topology.** RFC 0006 describes an internal
   Docker network and an edge container. The rule it enforces is general. The mechanism is
   not.

None of this hurts while Docker is the only real provider. Each one becomes a redesign the
day a second provider is written, and two planned pieces of work (workspaces that outlive a
session, and the edge) are about to build on exactly these fields.

## Decision

We will treat Docker as one backend and keep its assumptions inside
`internal/sandbox/docker.go`.

- **The provider attaches the workspace.** `Spec` names a workspace the control plane has
  prepared. The provider makes its contents appear at `/workspace` however it can: a bind
  mount for Docker, a copy or a volume for a sandbox on another machine. When the session
  ends, the provider makes the final contents available to the control plane again. Callers
  never assume the sandbox and the control plane share a filesystem.
- **The provider owns the route to the gateway.** The control plane tells the provider where
  the gateway can be reached. The provider is responsible for a working path from inside the
  sandbox (directly, through the edge, or through a tunnel) and returns it from
  `GatewayURL()`. If it cannot provide one, `Create` fails with a clear error.
- **The session sets the harness environment, not the provider.** Providers stop setting
  `ANTHROPIC_BASE_URL`. The session reads `GatewayURL()` and passes the variables the harness
  needs when it starts the harness. `Exec` accepts an environment for that purpose. A
  provider knows nothing about model providers or wire formats.
- **Network rules are a contract; the mechanism is the provider's.** The contract is the one
  in RFC 0006: the sandbox has no route out except to the gateway and to hosts on the
  manifest's allow-list. The internal network and edge container are how the Docker provider
  meets it. Another provider may meet it differently, and must meet all of it to report
  `NetworkEgressDeny`.
- **The lifecycle stays `Create` and `Remove`.** A sandbox lives exactly as long as its
  session, so there is no separate start or stop. Pause, resume and snapshot are added as
  optional capabilities when a feature needs them, and a provider declares which it supports.
- **`Enforced()` stays the gate.** Every provider reports honestly what it guarantees, and
  the control plane records the gaps as `policy.unenforced` or refuses the manifest.
- **One conformance test suite runs against every provider.** A provider is supported when
  it passes: workspace contents visible at `/workspace`, changes visible to the control plane
  after the session, the gateway reachable at `GatewayURL()`, nothing else reachable when
  egress is denied, and `Remove` safe to call twice.

## Consequences

- `sandbox.Spec` and `Instance.Exec` change shape. The Docker and `none` providers keep their
  behaviour, and `internal/session` takes over setting the harness environment.
- The persistent-workspace and edge work can be designed once, against the neutral
  interface, instead of once for Docker and again for the next provider.
- A sandbox on another machine pays for copying the workspace in and out. That cost is
  visible in the provider, where it can be measured and improved.
- The conformance suite is new code to maintain. It is also what makes "we support provider
  X" a checkable statement, and it gives the hosted-provider evaluation in RFC 0006 §10 a
  concrete pass or fail.
- RFC 0006 should say which of its sections are the contract and which are the Docker
  provider's implementation. That edit is left to the RFC.
- This does not choose the next provider. Firecracker remains the target for hosted use
  (ADR 0005), and a hosted provider must still meet RFC 0006 §10.
