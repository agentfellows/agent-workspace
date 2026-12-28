# How the edge works

Status: living document · Last updated: 2026-10-04
Related: [RFC 0006](rfcs/0006-sandbox-network-policy.md) (the design and what is left to build), [ADR 0004](decisions/0004-enforce-boundaries-outside-the-harness.md), [RFC 0003](rfcs/0003-model-gateway.md)

A picture-first explanation of how a sandbox reaches the network. Everything shown here is
built for the Docker sandbox and was checked with real sessions on 2026-10-04.

## 1. The picture

```text
                          THE MACHINE RUNNING aw

  ┌────────── session network  aw-net-<ID>  (no route to anywhere) ──────────┐
  │                                                                          │
  │  ┌─────────────────────┐                  ┌───────────────────────────┐  │
  │  │ SANDBOX container   │   model calls    │ EDGE container            │  │
  │  │                     │ ───── :8080 ───► │                           │  │
  │  │ Claude Code         │                  │  model door               │  │
  │  │ git, npm, tools     │  everything else │  proxy door + allow-list  │  │
  │  │ /workspace          │ ───── :3128 ───► │  counts bytes per host    │  │
  │  └─────────────────────┘                  └──────┬─────────────┬──────┘  │
  │   holds: a session token                         │             │         │
  │   holds no key and no edge secret                │             │         │
  └──────────────────────────────────────────────────┼─────────────┼─────────┘
                                                     │             │
                              session token          │             │  only hosts on
                              + edge secret          ▼             ▼  the allow-list
                                           ┌────────────────┐
                                           │ GATEWAY (aw)   │      THE INTERNET
                                           │ checks both    │
                                           │ budget, clock  │      github.com           ✓ if listed
                                           │ swaps in the   │      registry.npmjs.org   ✓ if listed
                                           │ real API key   │      anything else        ✗ 403
                                           │ meters tokens  │      private addresses    ✗ always
                                           └───────┬────────┘
                                                   ▼
                                            MODEL PROVIDER
```

Three things to take from it:

- **The sandbox has no way out of its own.** Its network connects to one other container,
  the edge, and nothing else.
- **The edge has two doors.** One for model calls, one for everything else.
- **The real API key never comes near the sandbox.** It lives in the gateway, on the far
  side of the edge.

## 2. Who holds what

| | Session token | Edge secret | Real API key |
|---|---|---|---|
| Sandbox | yes | no | no |
| Edge | passes it along | yes | no |
| Gateway | checks it | checks it | yes |

The gateway wants **both** the session token and the edge secret. The sandbox has only the
token, so a token copied out of a sandbox is useless: nothing but this session's edge can
add the secret.

## 3. Three requests, followed step by step

### A model call

```text
 Claude Code                  Edge :8080                 Gateway                Provider
 ───────────                  ──────────                 ───────                ────────
 POST /v1/messages ─────────►
 x-api-key: <session token>   adds the edge secret ────► edge secret ok?
                                                         session token ok?
                                                         budget left? not expired?
                                                         swap in the real key ───► runs the model
                              ◄──────────────────────── counts the tokens  ◄───── reply
 ◄──────────── reply
```

Nothing about this is on the allow-list. The model is always reachable, through the
gateway, and only through it.

### A host on the allow-list

The manifest has `allow: [github.com]`. The agent runs `git ls-remote https://github.com/...`.

```text
 git                          Edge :3128                              github.com
 ───                          ──────────                              ──────────
 CONNECT github.com:443 ────► is github.com:443 on the list?  yes
                              look up its address
                              is that address public?          yes
                              open the connection ───────────────────►
 ◄──── 200 Connection Established
 TLS, end to end ◄══════════════ bytes passed through, not read ═════► TLS
                              adds up bytes in and out
```

The edge never decrypts the traffic. It knows the host, the port and the byte counts.

### A host that is not on the list

The agent tries `gitlab.com`, which the manifest does not list.

```text
 git                          Edge :3128
 ───                          ──────────
 CONNECT gitlab.com:443 ────► is gitlab.com:443 on the list?  no
 ◄──── 403 Forbidden          notes: blocked, gitlab.com:443, not_allowed
       "gitlab.com:443 is not allowed in this session (not_allowed)"
```

`git` reports `CONNECT tunnel failed, response 403`. Nothing left the machine.

## 4. What you write in the manifest

```yaml
network:
  egress: deny                      # the default
  allow:
    - github.com                    # this host, ports 80 and 443
    - "*.githubusercontent.com"     # any subdomain, not the bare domain
    - github.com:22                 # one extra port
```

| You write | It allows | It does not allow |
|---|---|---|
| nothing at all | the model, through the gateway | every other host |
| `github.com` | `github.com` on 80 and 443 | `api.github.com`, `github.com:22` |
| `"*.githubusercontent.com"` | `raw.githubusercontent.com`, `a.b.githubusercontent.com` | `githubusercontent.com` itself |
| `github.com:22` | `github.com` on port 22 only | `github.com` on 443 |
| `egress: allow` | any public host, any port | private and local addresses, IP addresses |

Refused when the manifest is read: IP addresses, ranges such as `10.0.0.0/8`, a bare `*`, a
wildcard in the middle of a name, and single-word names such as `localhost`.

## 5. What is always refused

Whatever the allow-list says, including `egress: allow`:

| Attempt | Why it fails |
|---|---|
| A connection that ignores the proxy | The sandbox's network has no route out and resolves no outside names |
| An IP address instead of a name | Rules name hosts. `ip_literal` |
| An allowed name that points at a private or local address | The address is checked at the moment of connecting. `private_address` |
| The machine running `aw`, or a cloud metadata address | Both are private or link-local addresses |
| The gateway, directly | It is not on the sandbox's network, and it demands the edge secret |

## 6. What ends up in the session record

One line per host, added up, with no contents. From a real session that allowed
`github.com`:

```text
edge  network.allowed  {"host": "github.com", "port": 443, "connections": 1,
                        "bytes_in": 19383, "bytes_out": 1001}
edge  network.blocked  {"host": "api.anthropic.com", "port": 443,
                        "reason": "not_allowed", "count": 5}
```

The second line is Claude Code itself trying to reach Anthropic directly, outside its model
calls. It was refused, and now it is visible.

| Reason on a blocked line | Meaning |
|---|---|
| `not_allowed` | The host or port is not on the allow-list |
| `ip_literal` | An IP address was used instead of a name |
| `private_address` | The name resolved to a private or local address |
| `unreachable` | Allowed, but the connection could not be made |
| `refused_host` | Whoever runs the session refuses this host, whatever the manifest says. A fleet's worker does so with the fleet's server |
| `aw_away` | Allowed, but `aw` was not there to hold the session to its limits: see below |

The edge reports every 10 seconds and once more when it stops. To read them:

```sh
aw events <ID> | grep network
```

**When `aw` stops, the way out closes.** The edge's report also shows it that `aw` is there.
When nobody has answered for about a minute, the edge refuses every connection to the internet
and cuts the open ones. Without this, a sandbox left behind by an `aw` that crashed would keep
its internet access for as long as it is left. The edge opens again if `aw` answers, and
delivers the reports it kept.

## 7. One session, start to finish

```text
 1. create the session network (no route out)         aw-net-<ID>
 2. start the edge, give it the secret and the rules   aw-edge-<ID>
 3. wait until the edge says it is ready
 4. start the sandbox on the session network only      aw-<ID>
 5. the agent works: model calls and allowed hosts go through the edge
 6. the agent finishes, or the budget or the clock stops it
 7. remove the sandbox
 8. stop the edge; it sends its last report to the gateway
 9. remove the edge and the session network
10. record the session as ended
```

If any of steps 1 to 4 fails, whatever was created is removed again.

## 8. What the edge does not do

- **It does not read traffic.** HTTPS is tunnelled, not decrypted. If you allow a host that
  accepts uploads, data can be sent to that host.
- **It does not check that the TLS connection is really for the host that was asked for.**
  That check is designed in RFC 0006 and not built.
- **It has no cap on total bytes.**
- **It only helps tools that use a proxy.** `git` and `npm` do. Node's built-in `fetch` does
  not, so it fails even for an allowed host.
- **It does not exist for `--sandbox=none`.** That mode has no isolation at all.
- **With `--keep`, the edge is left running,** closed to the internet, and its last events are not recorded.

## 9. See it yourself

```sh
make build image

# Nothing allowed: the model works, GitHub does not.
aw run -f examples/manifests/headless.yaml \
   --prompt "Run: git ls-remote https://github.com/git/git HEAD   and tell me what happened"

aw events <ID> | grep network        # the blocked attempt is there

# While a session runs:
docker ps --filter label=agent-workspace.session     # aw-<ID> and aw-edge-<ID>
docker network ls | grep aw-                         # aw-net-<ID> and aw-out
```
