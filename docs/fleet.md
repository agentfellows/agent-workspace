# Running a fleet

A fleet is one server and many machines that run sessions for it, called workers. Your application talks to the server just as it talks to one `aw serve`.

**You may not need it.** [One cloud server](cloud-server.md) is simpler, and a larger one goes a long way. Use a fleet when one machine is not enough, or when sessions must run in several places.

```text
 your application,        ┌───── the server ─────┐         ┌──── a worker ────┐
 a participant's browser  │  aw fleet start      │◄────────│  aw worker start │
        │                 │  the model key       │  calls  │  its sandboxes   │
        └──── HTTPS ─────►│  who runs what       │   out   └──────────────────┘
                          └──────┬────────┬──────┘◄──────── another worker
                                 ▼        ▼
                            Postgres   the model provider
```

- **A worker calls the server,** and never the other way round. So it needs no open port and no public address. GitHub's self-hosted runners work the same way.
- **The model key is on the server only.** Workers call the model through it.
- **Sessions wait when every worker is full,** and start when there is room.

[RFC 0035](rfcs/0035-a-fleet-of-workers.md) has the design, and what happens when each part breaks.

## What you need

- **A name with HTTPS** for the server, such as `fleet.example.com`. Workers refuse to join over plain HTTP.
- **A Postgres database** for the fleet alone. If your application has a Postgres server, use the same one, with a separate database and login:

  ```sql
  CREATE ROLE aw_fleet LOGIN PASSWORD '...';
  CREATE DATABASE aw_fleet OWNER aw_fleet;
  ```

  Your application does not read these tables. It uses the API.
- **Workers that run nothing else.** Whoever controls Docker on a machine controls all of it.

Then choose: [machines with Docker](#machines-with-docker), [Kubernetes](#kubernetes) or [AWS](#aws).

## Machines with Docker

### The server

It runs no sandboxes, so it needs no Docker and can be small. Follow [the guide for one cloud server](cloud-server.md), with these differences:

- Leave out Docker, `make image` and gVisor. `make build` is enough.
- Put three lines in `/etc/agent-workspace/env`:

  ```sh
  AW_UPSTREAM_API_KEY=your-model-key
  AW_DATABASE_URL=postgres://aw_fleet:password@database.example.com/aw_fleet
  AW_API_KEY=a-long-random-text
  ```

- In `aw.service`, leave out `Requires=docker.service` and `docker.service`, and start:

  ```ini
  ExecStart=/usr/local/bin/aw fleet start --public-url https://fleet.example.com
  ```

- In the `Caddyfile`, use port 7272 in place of 7171.

### Each worker

Follow steps 1 and 2 of [the same guide](cloud-server.md#1-install), without Caddy, and make the account in step 3. `make image` builds every agent's image, which took 20 minutes on a small machine whose processor is shared (`t4g.medium`), so build on a larger one, or only the images you use. No port has to be open, so its firewall can refuse everything that comes in from outside. If you use `ufw`, mind the `aw-out` rule in step 5.

On the server, or anywhere that reaches it, ask for a code. It works once, within 15 minutes:

```sh
export AW_FLEET=https://fleet.example.com AW_API_KEY=...
aw fleet join-code
```

On the worker:

```sh
sudo -u aw AW_HOME=/var/lib/agent-workspace aw worker join https://fleet.example.com THE-CODE
```

Then run it as a service, with the `aw.service` from the guide, this line in it, and no `EnvironmentFile`:

```ini
ExecStart=/usr/local/bin/aw worker start --slots 4 --docker-runtime runsc --label region=eu
```

- **`--slots`** is how many sessions it has at once. A sandbox may use up to 4 GB of memory.
- **`--label`** is for choosing. A session with `"needs": {"region": "eu"}` runs only there.

## Kubernetes

[`deploy/kubernetes/fleet.yaml`](../deploy/kubernetes/fleet.yaml) has the server, and two workers. Each worker's pod has a Docker of its own, where the sandboxes run.

**That Docker is privileged,** which Kubernetes needs for Docker inside a pod. It controls the machine it is on, so give the workers machines with nothing else on them. The file shows where. If your cluster forbids privileged pods, run the server there and the workers on machines outside.

1. **Put the images in your registry.** Build them, and push the ones you use under your own names:

   ```sh
   make image aw-image
   for i in aw edge claude-code; do
     docker tag agent-workspace/$i:latest registry.example.com/$i:1
     docker push registry.example.com/$i:1
   done
   ```

   The Docker in each pod fetches the edge and the agent's image itself, so it must be able to reach the registry without a password.

2. **Change the lines marked `CHANGE`** in `fleet.yaml`, and the storage if 20 GB for each worker does not suit. The cluster needs a default storage class, or the workers' pods stay `Pending`. A new EKS cluster has none: add the `aws-ebs-csi-driver` add-on and a class that uses it.

3. **Make the secrets.** The certificate is for the server's name, as from cert-manager:

   ```sh
   kubectl create namespace agent-workspace
   kubectl -n agent-workspace create secret tls aw-fleet-tls --cert=tls.crt --key=tls.key
   kubectl -n agent-workspace create secret generic aw-fleet \
     --from-literal=AW_API_KEY=... --from-literal=AW_UPSTREAM_API_KEY=... --from-literal=AW_DATABASE_URL=...
   ```

4. **Start it,** and point the name at the address that the `aw-fleet` service gets:

   ```sh
   kubectl apply -f deploy/kubernetes/fleet.yaml
   kubectl -n agent-workspace get service aw-fleet
   ```

5. **Let each worker join,** once. It remembers, also when its pod is replaced:

   ```sh
   export AW_FLEET=https://fleet.example.com AW_API_KEY=...
   aw fleet join-code
   kubectl -n agent-workspace exec aw-worker-0 -c worker -- aw worker join https://fleet.example.com THE-CODE
   ```

   For more workers, raise `replicas`, and let the new ones join.

In a session file, name the agent's image as it is in your registry: `workspace: {image: "registry.example.com/claude-code:1"}`.

**A pod's sandboxes go with it.** When a worker's pod is replaced, its sessions end as `interrupted`, shared ones too. So drain a worker first.

To try it all on your own computer, in a cluster that is removed again: `make image aw-image`, then `./deploy/kubernetes/test-local.sh`.

## AWS

- **The server** goes on a small EC2 instance, and the database on RDS or on your own Postgres. [Machines with Docker](#machines-with-docker) applies as it is.
- **Workers** are EC2 instances with Docker. Put them in a private subnet with a way out (a NAT gateway), and a security group that lets nothing in.
- **On EKS,** [Kubernetes](#kubernetes) applies, with a node group for the workers alone. Fargate does not allow privileged pods.
- **Sandboxes on Lambda MicroVMs** use `aw worker start --sandbox lambda`, on a server set up as in [its guide](aws-lambda.md). One worker for each stack. `aw serve` with these sandboxes has run on AWS; a worker with them has not yet.

## Looking after it

**Several applications** can share a fleet, each with its own key: `aw app add NAME`, with `AW_FLEET` set as above. See [a key for each application](service-api.md#a-key-for-each-application). Update the workers together with the server: one from before applications existed refuses their sessions.

```sh
aw fleet workers             # who is there, and how full
aw fleet drain worker-3      # no new sessions; the running ones finish
aw fleet resume worker-3
aw fleet remove worker-3     # its key stops working at once, and its sessions end
```

**More or fewer machines.** `GET /v1/capacity` says how many sessions wait and how many slots are free. Add a machine while some wait. Drain one, and stop it once it has no sessions, when many slots stay free. The fleet does not start machines itself.

**Update** the server first, then the workers one at a time, all to the same version. While the server is away, sessions run on, but their model calls fail. With Docker on the machine itself, shared sessions go on through a worker's update ([how](cloud-server.md#update-it)).

**Back up the database,** as you do your others: it has every session's record. Files, saved workspaces and recordings stay on the worker that ran the session, so back up its `/var/lib/agent-workspace` too, [as here](cloud-server.md#back-it-up).

### When something is wrong

| You see | Likely cause |
|---|---|
| `aw worker join` says the join code is wrong, used or too old | Ask for a new one |
| A certificate error on the worker | The server's certificate is not from a public authority: join with `--root-cert` |
| A session stays `queued` | `aw fleet workers`: all full, draining or offline, or none has the labels it needs |
| A session ended with `its worker was not connected for 5m0s` | The machine or its network was gone. The session is not started again, since a task done twice may do harm twice |
| Model calls fail with `the worker's clock is more than 5m0s off` | Set the worker's clock, with NTP |
| `neither the fleet's server nor this worker has a model key` | `AW_UPSTREAM_API_KEY` is missing on the server |

## What a fleet does not do

- **It has one server.** When that is away, no session starts, and running ones have no model.
- **It does not move a running session** to another worker.
- **It does not start or stop machines.**

## How this page was checked

**On 2026-12-28, on a Mac:** a server and workers over HTTPS with a certificate of our own; sessions of a real agent in Docker, waiting, shared, and with a worker stopped, killed and restarted; and the Kubernetes set-up in a small local cluster (k3s), with two workers, four sessions and a replaced pod.

**The same day, on rented machines in AWS,** set up as this page says, with the services under systemd, gVisor, and Caddy with a certificate of our own:

- Two workers, to which nothing could connect, had seven sessions with room for four: three waited, and all completed.
- A shared session went on through a restart of its worker's service, and a headless one through a restart of the server's.
- One worker's machine lost its power with two sessions running. Started again within 5 minutes, it joined by itself, its sessions ended as `interrupted`, and it ran the one that had waited for it. The second time it stayed off, and after 5 minutes its sessions ended with an error that says so.
- A Mac at home joined with a code, listened on no port, and ran two sessions.
- One program, written with the Go SDK for `aw serve`, got the same answers from the fleet.
- On EKS: two workers, four sessions through AWS's load balancer, and a replaced pod that came back with its disk.
- The model key was on no worker's disk.

The model provider was a stand-in each time. **Not yet checked:** a fleet left running for days, and more than three machines.
