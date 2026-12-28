# RFC 0006: Sandbox network policy

- **Status:** Accepted · partially implemented
- **Created:** 2026-09-28
- **Component:** `internal/sandbox`, `internal/edge` (new), `internal/manifest`
- **Related:** [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0005](../decisions/0005-docker-cli-sandbox-for-m0.md), [RFC 0001](0001-session-manifest.md), [RFC 0003](0003-model-gateway.md), [RFC 0005](0005-relay-and-joining.md)

## Summary

Sandboxes get no network access except through a per-session **edge**: a small proxy
container that is the sandbox's only way out. The edge forwards model traffic to the
gateway and lets through connections to hosts on the session's allow-list. Everything else
fails closed. This closes the largest M0 gap, where egress is unrestricted, and fixes
gateway reachability on Linux as a side effect. The RFC also sets the criteria a hosted
sandbox provider must meet to be used instead of Docker.

## Motivation

In M0 the sandbox is on Docker's default bridge network so it can reach the gateway on the
host through `host.docker.internal`. That means:

- **The agent can reach anything on the internet.** A manifest's `network.egress: deny` is
  recorded as `policy.unenforced`.
- It can also reach the host itself, other containers, and cloud metadata endpoints
  (`169.254.169.254`), which can leak credentials on cloud hosts.
- On Linux, a gateway bound to `127.0.0.1` isn't reachable from containers at all.

The threat model is the usual one ([ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md)):
the agent and the participant are untrusted, and the network rules must hold even if the
agent is instructed to break them.

## Design

**What every provider must do, and what is Docker's way of doing it** ([ADR 0010](../decisions/0010-sandbox-interface-free-of-docker-assumptions.md)). The contract is: no way out of the sandbox, name lookups included, but to the gateway and to the hosts allowed (sections 2, 3 and 5), what is recorded (6), and what is reported as enforced (9). The networks and containers of section 1 and the DNS of section 4 are how the Docker provider meets it. `TestProvidersConform` in `internal/sandbox` checks the contract on real sandboxes.

### 1. Topology

```text
                 per session                                        host / outside
 ┌──────────────────────────────────────────────────────┐
 │  network aw-net-<id>  (--internal: no route out)      │
 │                                                       │
 │  ┌──────────────┐        ┌────────────────────────┐   │   network aw-out
 │  │   sandbox    │──────► │  edge  (aw edge)       │───┼──────────────────► gateway ──► model provider
 │  │ agent, shim  │  :8080 │  model forwarder       │   │
 │  │              │  :3128 │  allow-list proxy      │───┼──────────────────► allowed hosts only
 │  │ dns → edge   │  :53   │  DNS                   │   │
 │  └──────────────┘        └────────────────────────┘   │
 └──────────────────────────────────────────────────────┘
```

- **`aw-net-<id>`** is created with `docker network create --internal`. Containers on it
  can talk to each other but have no route to the host or the internet.
- **Only two containers join it:** the session's sandbox and its edge. Sandboxes of
  different sessions never share a network.
- **The edge** (the `aw` binary in `edge` mode, non-root, read-only filesystem, all
  capabilities dropped) is also attached to an outbound network, `aw-out`. It's the only
  thing that can reach the gateway or the internet on the sandbox's behalf.
- IPv6 is disabled on `aw-net-<id>` so there's one address family to reason about.

### 2. Model traffic

```text
sandbox env:  ANTHROPIC_BASE_URL = http://edge:8080
edge:         forwards /v1/* to the gateway over aw-out, authenticated with a per-session edge secret
gateway:      unchanged (RFC 0003): session token check, budget, expiry, key swap, metering
```

- The sandbox never talks to the host, so `host.docker.internal` and the Linux
  `--gateway-addr` workaround both go away.
- The gateway only accepts connections that carry a valid edge secret, so a session token
  leaked out of a sandbox can't be used from anywhere else.
- Budget and policy enforcement stay in one place (the gateway), which tenant caps (M3)
  depend on.

### 3. Allow-list proxy

The sandbox gets `HTTPS_PROXY` / `HTTP_PROXY` pointing at `http://edge:3128` and
`NO_PROXY=edge`. The edge is a forward proxy:

- **HTTPS:** `CONNECT host:443` is allowed only if `host` matches the allow-list. The edge
  then checks the TLS ClientHello's SNI matches the same host, and tunnels bytes without
  decrypting them.
- **HTTP:** plain requests are allowed only to allow-listed hosts on port 80.
- **Ports:** 443 and 80 by default. Other ports must be explicit in the allow-list (e.g.
  `github.com:22` for git over SSH).
- **No IP literals.** Rules name hosts, and requests for raw IPs are refused.
- **Resolved-address check.** After resolving an allowed host, the edge refuses to connect
  if any address is loopback, private (RFC 1918), link-local, the cloud metadata range, or
  the host's own addresses. This stops DNS-rebinding tricks with an allowed name.

Tools that ignore proxy variables simply can't connect, because the internal network has
no route out. That's the intended failure mode: **anything not explicitly allowed fails
closed.**

### 4. DNS

- The sandbox's only resolver is the edge (`--dns <edge IP>`).
- The edge answers the internal names (`edge`) and returns `NXDOMAIN` for everything else.
  Proxy-aware tools don't need DNS, because the proxy resolves on their behalf.
- This closes DNS as a covert channel: the sandbox can't make arbitrary lookups that reach
  outside resolvers.
- To verify during implementation: Docker's embedded DNS on `--internal` networks must not
  forward external queries when `--dns` is set.

### 5. Allow-list syntax (manifest changes to RFC 0001)

```yaml
network:
  egress: deny                        # deny (default) | allow
  allow:
    - registry.npmjs.org              # exact host, ports 80/443
    - "*.githubusercontent.com"       # any subdomain (not the apex)
    - github.com:22                   # explicit port
  max_egress_mb: 500                  # optional cap on bytes out through the proxy
```

- `egress: allow` means the edge proxies any public host, still with the private-range and
  metadata blocks from §3. It's for sessions that need the open internet; the record shows it.
- The model endpoint is always reachable and never listed.
- Validation (in `internal/manifest`) rejects IP literals, CIDRs, bare wildcards (`*`),
  wildcards in the middle of a name, and ports outside 1–65535.

### 6. What is logged

To keep the ledger small, the edge aggregates per host per minute:

| Event | Payload |
|---|---|
| `network.allowed` | `{host, port, connections, bytes_in, bytes_out}` per host per minute |
| `network.blocked` | `{host, port, reason: not_allowed \| private_address \| ip_literal \| refused_host \| sni_mismatch \| cap_exceeded, count}` |
| `network.dns_refused` | `{name_hash, count}` (names are hashed; lookups can contain data) |
| `network.cap_exceeded` | `{limit_mb}` once |

Blocked attempts are useful evidence as well as security signals: "the agent tried to reach
pastebin.com twice" is something a reviewer may want to see.

### 7. What allow-listing can't prevent

Rules restrict *where* traffic goes, not *what* it carries. Without decrypting TLS, the edge
can't tell `GET` from `POST`. If a session allows a host that accepts uploads (a code host,
a package registry with publishing, a paste site), a determined participant with their own
credentials for that host can send data to it.

Mitigations:
- Allow the narrowest hosts that work (for example `registry.npmjs.org`, not `*.npmjs.com`).
- **Read-only package mirrors (phase 2).** For common ecosystems the edge acts as a caching
  mirror: the sandbox's package manager is pointed at `http://edge:4873` (npm), a PyPI
  simple index or a Go module proxy, and the edge fetches upstream over HTTPS allowing only
  downloads. The manifest names ecosystems instead of hosts:
  ```yaml
  network:
    packages: [npm, pypi, go]
  ```
  This gives dependency installs without opening a host that accepts uploads.
- Leave git push unavailable by default (no credentials in the sandbox), as today.

We deliberately don't intercept TLS: it would require installing our CA in every sandbox,
breaks certificate-pinned tools, and increases what the edge sees.

### 8. MCP servers

- **Local (stdio) MCP servers** run inside the sandbox and are subject to the same network rules.
- **Remote MCP servers** are hosts. `tools.mcp.allow` entries that are URLs are added to the
  edge allow-list automatically; the gateway's MCP policy ([RFC 0003](0003-model-gateway.md)
  open questions) controls which ones the agent may use.

### 9. Enforcement reporting

| Provider | `NetworkEgressDeny` | Notes |
|---|---|---|
| `docker` (M1, with edge) | ✅ | This RFC |
| `none` | ❌ | Unchanged; still records `policy.unenforced: network.egress` |
| Hosted provider | Per provider | Only ✅ if it meets the criteria in §10 |

When every manifest network policy is enforced, the M1 exit criterion "no
`policy.unenforced` events for a Docker session using the reference manifest" is met for
networking.

### 10. Hosted sandbox providers

A hosted provider (E2B, Daytona, or similar) could replace Docker for hosted deployments,
behind the same `sandbox.Provider` interface. It qualifies only if we can keep every
guarantee above. Evaluation criteria, to be checked hands-on rather than from marketing
pages:

| Criterion | Requirement |
|---|---|
| **Egress control** | Either deny-all egress with a route to our edge only, or a domain allow-list we control, plus private-range and metadata blocks |
| **Model routing** | All model traffic can be forced through our gateway; no direct path to providers |
| **Terminal attach** | We can run `aw-shim` as the main process and attach to it ([RFC 0005](0005-relay-and-joining.md)) |
| **Isolation** | MicroVM or equivalent per session; no shared kernel with other tenants |
| **Lifecycle** | Create, destroy and time-limit from our control plane; destroy within seconds on expiry |
| **Cold start** | Comparable to or better than Docker plus repo clone |
| **Logs and data** | Terminal bytes and files stay under our control; no provider-side recording we can't turn off |
| **Cost and regions** | Per-second billing; regions near users |
| **Exit** | Self-hostable or replaceable without changing the relay or the manifest |

Outcome options: keep Docker plus edge (and later Firecracker) as the reference, and add
qualifying hosted providers as optional backends. [RFC 0033](0033-running-in-the-cloud.md)
compares two of them and sets a trial.

## Alternatives considered

- **Host firewall rules (iptables/nftables per container).** Precise, but needs root on the
  host, differs between Linux and Docker Desktop (where the containers run in a VM), and is
  easy to get wrong. The edge works the same everywhere Docker does.
- **No network at all (`--network none`) with a Unix-socket bridge for model traffic.**
  Very strict, but mounting host sockets into containers is unreliable on Docker Desktop,
  and allow-listed package installs would need a second bridge.
- **One shared edge per host.** Fewer containers, but one proxy would see traffic from many
  sessions and must map source addresses to policies correctly; a bug leaks one session's
  allow-list to another. Per-session edges are simpler to trust. Revisit if container count
  becomes a problem.
- **Transparent proxy (redirect all traffic without proxy variables).** Catches tools that
  ignore proxy settings, but needs `NET_ADMIN` and firewall rules. Fail-closed already
  handles those tools safely; transparency is a convenience for later.
- **TLS interception for method or path rules.** Rejected (§7).

## Security considerations

- The sandbox keeps all capabilities dropped (including `NET_RAW`, so no raw sockets or
  spoofing), `no-new-privileges`, and pid and memory limits.
- The edge runs non-root with a read-only root filesystem and no capabilities beyond
  binding its ports. It holds the per-session edge secret but never provider keys.
- The gateway accepts model traffic only from edges (edge secret) with a valid session
  token.
- Container escape (kernel vulnerabilities) is out of scope for this RFC; stronger
  isolation (gVisor or Firecracker) is the answer there.
- Network events never log request contents, only hosts, ports and byte counts; DNS names
  are hashed.

## Open questions

- Per-session edge overhead at scale (memory, start time). Measure before M1 ships.
- Should `egress: allow` exist at all, or should sessions always list hosts?
- Default `max_egress_mb` when not set: none, or a generous safety cap such as 2 GB?
- Package mirror scope for phase 2: which ecosystems first (npm, PyPI, Go, Maven)?
- Should blocked attempts be shown live to the participant ("github.com isn't allowed in
  this session"), or only recorded? Showing them avoids confusion; recording alone avoids
  hinting at what's allowed.

## Implementation status

[How the edge works](../edge.md) explains what is built, with pictures.

The first part is built for the Docker provider (2026-10-04): the per-session internal
network, the edge container, the model forwarder, the allow-list proxy, the edge secret,
and `network.allowed` / `network.blocked` events.

| Section | Status |
|---|---|
| §1 Topology | ✅ `aw-net-<id>` (internal), `aw-out`, one edge per session. The edge is `aw edge` in a `scratch` image: non-root, read-only, no capabilities |
| §2 Model traffic | ✅ The sandbox talks to `http://edge:8080`. The gateway demands the edge secret on every request when the sandbox enforces egress |
| §3 Allow-list proxy | ✅ CONNECT and plain HTTP, default ports 80 and 443, explicit ports, no IP literals, and the resolved-address check done at connect time. ❌ The TLS SNI check is not built |
| §4 DNS | ✅ by Docker, with no DNS server in the edge. See the first finding. ❌ `network.dns_refused` is not recorded |
| §5 Allow-list syntax | ✅ Exact hosts, `*.` subdomains, explicit ports, validated in `internal/manifest`. ❌ `max_egress_mb` is not built |
| §6 Logging | ✅ `network.allowed` and `network.blocked`, added up per host. Reported every 10 seconds and when the edge stops, not per minute. ❌ `cap_exceeded` and `sni_mismatch` |
| §7 Package mirrors | ❌ Not built |
| §8 MCP servers | ❌ Remote MCP URLs are not added to the allow-list automatically. The application's own services, including MCP servers, are reached through the gateway instead ([RFC 0013](0013-tool-services.md)) |
| §9 Enforcement reporting | ✅ The Docker provider reports `NetworkEgressDeny`. `none` is unchanged |

Checked with real Claude Code in Docker on macOS (Docker 29.7.2):

- With no hosts allowed, the model was still reachable and `git ls-remote` of a GitHub
  repository failed with "CONNECT tunnel failed, response 403".
- With `github.com` allowed, the same command succeeded, and a host not on the list and an
  IP address were both refused.
- From inside the sandbox, ignoring the proxy: a direct HTTPS request failed to resolve, and
  a direct connection to the host's address had no route.
- With `egress: allow`, a public host was reachable and `host.docker.internal` was refused
  as a private address.
- The sandbox's environment did not contain the edge secret, and the edge did not contain
  the provider key.
- An expired session and a missing edge image both left no containers or session networks.

### Findings

1. **Docker closes DNS on an internal network by itself.** On Docker 29.7.2 a container on
   an `--internal` network could not resolve outside names (`EAI_AGAIN`) or reach an outside
   address (`ENETUNREACH`). So the edge runs no DNS server, and §4's open item is answered
   for this version. Other Docker versions need the same check.
2. **The harness phones home.** With egress denied, the ledger shows Claude Code trying
   `api.anthropic.com` directly, apart from its model calls through the gateway. With
   `egress: allow` it also reached a Datadog log intake host. Before the edge, those calls
   left the sandbox unseen. They are now refused or recorded.
3. **A tool must use the proxy to get out.** `git` honours the proxy variables. Node's
   built-in `fetch` does not, so it fails even for an allowed host. That is the intended
   fail-closed behaviour, and it will surprise people.
4. **The edge's last report needs the gateway.** The sandbox and its edge are now removed
   before the gateway stops, so `sandbox.removed` comes before `session.ended` in the
   ledger. With `--keep` the edge is not stopped and its last events are not recorded.

Still to do in this RFC: the SNI check, `max_egress_mb`, package mirrors, MCP URLs, showing
a blocked attempt to the participant, and measuring the edge's start-up cost (a whole
headless session, edge included, took about 6 seconds here).
