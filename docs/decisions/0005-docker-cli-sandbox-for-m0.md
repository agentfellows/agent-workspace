# ADR 0005: Docker, driven via its CLI, as the M0 sandbox

- **Status:** Accepted
- **Date:** 2026-09-26

## Context

M0 needs a workspace isolated from the owner's machine that runs on a developer laptop
(macOS or Linux). Options: Docker via the Go SDK, Docker via the `docker` CLI, or a microVM
(Firecracker, which doesn't run natively on macOS).

## Decision

- M0 uses **Docker via the `docker` CLI** (`internal/sandbox/docker.go`): one long-lived
  container per session (`sleep infinity`), the workspace bind-mounted at `/workspace`, all
  capabilities dropped, `no-new-privileges`, and pid and memory limits. The harness runs via
  `docker exec -it`.
- A **`none` provider** runs the harness directly on the host. It only isolates the model
  credential. It exists so the gateway, ledger and TUI can be exercised without Docker.
- Providers implement the `sandbox.Provider` interface and report what they enforce through
  `Enforced()`.

## Consequences

- The CLI keeps the dependency tree small and matches what users would type when debugging.
  We can switch to the SDK later without changing the interface.
- **Egress is not restricted in M0.** The container reaches the host gateway through
  `host.docker.internal`, which needs a normal bridge network. M1 puts the gateway on an
  internal Docker network as the sandbox's only route out.
- On Linux, a gateway bound to `127.0.0.1` isn't reachable from containers. Use
  `--gateway-addr` with the docker bridge IP until M1 moves the gateway into the network.
- Firecracker remains the target for hosted, multi-tenant use.
