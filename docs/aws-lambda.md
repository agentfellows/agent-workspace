# Sandboxes on AWS, one virtual machine a session

`aw serve --sandbox lambda` starts an [AWS Lambda MicroVM](https://docs.aws.amazon.com/lambda/latest/dg/microvms.html), a small virtual machine, for each session, and ends it with the session. It is setup 3 of [RFC 0033](rfcs/0033-running-in-the-cloud.md).

**You may not need it.** [One cloud server with Docker](cloud-server.md) is simpler. This is for more sessions at once than one server holds, or a number that jumps.

**New.** The code here ran on AWS on 2026-12-28, with a stand-in for the model: every check a sandbox must pass, four sessions at once, a shared one, and the clean-up after `aw` was killed. It has not yet been used for long or with many sessions. Try it with sessions that do not matter first.

```text
 your application       ┌──────────── a private network of its own ────────────┐
        │               │                                                      │
        └── HTTPS ─────►│  a small server ────────────► one machine a session  │
                        │  aw serve, the model key  ◄── the agent, the project │
                        │        │                      (no other way out)     │
                        └────────┼─────────────────────────────────────────────┘
                                 ▼
                          the model provider
```

## What it costs

Estimates for `us-east-1`, from AWS's prices in December 2026:

- **The server and its network:** about 4 cents an hour, sessions or none.
- **Each sandbox** with 2 GB: about 13 cents an hour, while its session runs.

## Set it up

On your own computer you need this repository, Go, `zip`, the `aws` command line logged in to your account, and [its Session Manager plugin](https://docs.aws.amazon.com/systems-manager/latest/userguide/session-manager-working-with-install-plugin.html).

```sh
export AWS_REGION=us-east-1
./deploy/aws/setup.sh up --web        # the server and the closed network; a few minutes
./deploy/aws/setup.sh image pi        # an agent's image; again for each agent you use
./deploy/aws/setup.sh check
./deploy/aws/setup.sh shell           # a shell on the server
```

`--web` opens ports 80 and 443 to the internet. Leave it out if nothing outside calls the server.

On the server, follow [the guide for one cloud server](cloud-server.md), with these differences:

- Leave out Docker, `make image` and gVisor. `make build` is enough.
- In `aw.service`, leave out `Requires=docker.service` and `docker.service`. Add `EnvironmentFile=/etc/agent-workspace/lambda.env`, which the set-up wrote, and start `aw` with:

```ini
ExecStart=/usr/local/bin/aw serve --sandbox lambda --public-url https://aw.example.com
```

`aw` should say that the sandboxes' network is closed, and then that it is serving.

## What `aw` does by itself

- **Every session ends when `aw` stops.** Shared sessions go on through a restart only with Docker and Apple's containers.
- **It checks the network each time it starts,** and does not start when a sandbox could reach more than its edges, or AWS's name server. It does not check again while it runs, so restart it after any change to the network.
- **It ends machines left behind** by an `aw` that was killed. It takes every machine of its stack's images for its own, so **run one `aw serve` for each stack.**
- **It gives each machine a time limit,** 30 minutes past the longest the session may last. If all else fails, AWS ends it then.
- **It copies the workspace back** while the session runs, 30 seconds after the last copy ended, and once more at the end.

## Limits

- **7 hours 30 minutes** is the longest session: AWS ends a machine after 8 hours. For a shared session, the wait for its participant counts too, and is 24 hours unless you say otherwise, so give `join_by`.
- **Images** are those you built with `setup.sh image`, asked for as `agent-workspace/<name>`. For one of your own, add `images/<name>/Dockerfile`. It needs `curl`, `iptables` and a user with the number 1000.
- **How many at once** is set by your account's limit on MicroVM memory. A new account may have as little as 8 GB, four sandboxes. AWS raises it on request.
- **`aw run`** does not have it, only `aw serve`.
- **Never give a sandbox an AWS role.** A machine has an address that would hand out the role's credentials. `aw` shuts it to the agent, but an agent that became root in its machine could open it again ([the exception](rfcs/0033-running-in-the-cloud.md#the-trials)).

## Remove it

```sh
./deploy/aws/setup.sh down
```

This removes the server's disk too, with every session's record and workspace. Copy what you want to keep first.

## Try it with no AWS account

`./deploy/aws/test-local.sh` rehearses all of it on your computer with Docker, in about a minute and a half. It tests our code, and says nothing of AWS's own network.
