# Running on one cloud server

This puts `aw serve` and its sandboxes on one rented Linux server, such as one from Hetzner, AWS or DigitalOcean. Your application, and anyone you send a link to, reaches it at a web address of yours.

It is setup 2 of [RFC 0033](rfcs/0033-running-in-the-cloud.md), and the right start for most teams. When one server is not enough, first take a larger one.

```text
 your application,          ┌───────────────── the server ─────────────────┐
 a participant's browser    │                                              │
        │                   │  Caddy ──► aw serve ──► a sandbox a session, │
        └── HTTPS :443 ────►│  (HTTPS)   (loopback)   in Docker            │
                            │               │                              │
                            └───────────────┼──────────────────────────────┘
                                            ▼
                                     the model provider
```

Only Caddy, a small web server, faces the internet. It gets the HTTPS certificate and renews it by itself. `aw serve` listens on the server's own loopback address, which nobody outside can reach.

## What you need

- **A server** with Ubuntu 24.04. Each sandbox may use up to 4 GB of memory, so 16 GB holds about 3 busy sessions at worst, and more when they are light.
- **A name** pointing to it, such as `aw.example.com`. Use your own wherever this page says that.
- **Your model key.**

Use the server for nothing else. The account that runs `aw` controls Docker, and whoever controls Docker controls the whole server.

Run the commands below as root, or put `sudo` before each.

## 1. Install

```sh
apt-get update
apt-get install -y docker.io docker-buildx caddy golang-go make git sqlite3 curl jq

git clone https://github.com/agentfellows/agent-workspace /opt/agent-workspace
cd /opt/agent-workspace
make build image
install -m 755 bin/aw /usr/local/bin/aw
```

`make` fetches the version of Go it needs by itself.

## 2. Give each session a kernel of its own

Without this, every sandbox shares the server's kernel, and a flaw in it would be a way out. gVisor closes that, and works on ordinary cloud servers. Add its package repository as [its guide](https://gvisor.dev/docs/user_guide/install/) says, then:

```sh
apt-get install -y runsc
runsc install                # registers it with Docker
systemctl restart docker
```

[Sandbox runtimes](sandbox-runtimes.md) compares it with the other choices.

## 3. Run `aw serve` as a service

Make an account for it, and a file for your model key that only root can read:

```sh
useradd --system --create-home --home-dir /var/lib/agent-workspace --shell /usr/sbin/nologin aw
usermod -aG docker aw
chmod 700 /var/lib/agent-workspace

install -d /etc/agent-workspace
install -m 600 /dev/null /etc/agent-workspace/env
nano /etc/agent-workspace/env      # write one line: AW_UPSTREAM_API_KEY=your-key
```

Create `/etc/systemd/system/aw.service`:

```ini
[Unit]
Description=Agent Workspace
Requires=docker.service
After=docker.service network-online.target
Wants=network-online.target

[Service]
User=aw
Environment=AW_HOME=/var/lib/agent-workspace
EnvironmentFile=/etc/agent-workspace/env
ExecStart=/usr/local/bin/aw serve --docker-runtime runsc --public-url https://aw.example.com
Restart=on-failure
# Let aw let go of shared sessions, and end the others, before anything is killed.
KillMode=mixed
TimeoutStopSec=90

[Install]
WantedBy=multi-user.target
```

Start it:

```sh
systemctl daemon-reload
systemctl enable --now aw
journalctl -u aw -n 20       # should say: serving on http://127.0.0.1:7171
```

The cleanup removes every sandbox on the server, so do not also use `aw run` there.

## 4. Put HTTPS in front

Replace what is in `/etc/caddy/Caddyfile`:

```text
aw.example.com {
	reverse_proxy 127.0.0.1:7171
}
```

```sh
systemctl reload caddy
```

## 5. Close everything else

**Use your cloud provider's firewall** if it has one. Allow ports 80 and 443 from anywhere, and 22 (SSH) from your own address. It stands outside the server, so it does not get in the sandboxes' way.

**With `ufw`, the firewall on the server itself, one more rule is needed.** Without it the agent cannot reach its model: the session hangs, with no clear error. Give the network the sandboxes call out from a fixed name, and allow it:

```sh
systemctl stop aw
docker network rm aw-out 2>/dev/null
docker network create -o com.docker.network.bridge.name=aw-out aw-out

ufw allow 22/tcp
ufw allow 80/tcp
ufw allow 443/tcp
ufw allow in on aw-out
ufw enable
systemctl start aw
```

If the server is also on a private network with others, keep out any machine you do not trust. One there could knock on a running session's gateway. It would still need two secrets of that session to get an answer.

## 6. Try it

On the server, read the key your application will use:

```sh
cat /var/lib/agent-workspace/api-key
```

Then, on your own computer, in a checkout of this repository:

```sh
KEY=...                                  # the key from above
API=https://aw.example.com/v1

curl -s $API/health                      # {"ok":true}

ID=$(jq -n --rawfile manifest examples/manifests/headless.yaml \
       --arg prompt "Say hello" '{$manifest, $prompt}' |
     curl -s -H "Authorization: Bearer $KEY" -d @- $API/sessions | jq -r .id)
curl -sN -H "Authorization: Bearer $KEY" "$API/sessions/$ID/events?follow=1"
curl -s -H "Authorization: Bearer $KEY" $API/sessions/$ID/output
```

The first event, `session.created`, should say `"sandbox_runtime":"runsc"`. Links from [sharing a session](sharing-a-session.md) now start with `https://aw.example.com` and work from anywhere.

## Looking after it

### Back it up

Everything `aw` keeps is in `/var/lib/agent-workspace`: the record of every session, their files, saved workspaces and the API key. Save this as `/usr/local/sbin/aw-backup`:

```sh
#!/bin/sh
set -e
to=/var/backups/agent-workspace
install -d -m 700 "$to"
rm -f "$to/aw.db"
sqlite3 /var/lib/agent-workspace/aw.db ".backup $to/aw.db"
tar -C /var/lib/agent-workspace --exclude='./aw.db*' -czf "$to/files.tar.gz" .
```

- **Do not just copy `aw.db`** while `aw` runs. Its newest entries are in another file beside it, and would be missing. The `sqlite3` command gets them all.
- **It can run while sessions do.** A file an agent is writing at that moment may be saved half done.
- **Copy the result off the server,** and treat it as a secret: it holds the API key and the sessions' files. For a shared session that was running, it also holds the keys to its tools and to the terminal. Your model key is not in it.

To restore, on a server set up as above:

```sh
systemctl stop aw
rm -f /var/lib/agent-workspace/aw.db*
tar -C /var/lib/agent-workspace -xzf files.tar.gz
cp aw.db /var/lib/agent-workspace/
chown -R aw:aw /var/lib/agent-workspace
systemctl start aw
```

### Update it

**Shared sessions go on through an update.** The agent keeps working in its sandbox while `aw` is stopped. When `aw` is back, the participant's page connects again by itself, at the screen it had ([RFC 0034](rfcs/0034-shared-sessions-survive-a-restart.md)). While `aw` is away:

- **The agent has no model.** A call that was under way is cut. [What each agent does then](sharing-a-session.md#when-aw-serve-restarts).
- **After about a minute it has no internet either,** not even the sites you allowed.
- **The session's time runs on.**

**Other sessions end** when `aw` stops, recorded as `interrupted`: headless ones, warm ones and `aw run`'s. Check first whether one is running:

```sh
sudo -u aw AW_HOME=/var/lib/agent-workspace aw sessions
```

If your `aw.service` has `ExecStartPre` lines from an older version of this page, **take them out first.** They remove every sandbox at the start, the ones to go on with too. `aw` now removes what a crash left behind by itself.

```sh
cd /opt/agent-workspace
git pull
make build image
install -m 755 bin/aw /usr/local/bin/aw
systemctl restart aw
```

**Restarting Docker, or the server, does end shared sessions,** since it stops their sandboxes. An update of the `docker.io` package does that. They are recorded as `interrupted`, with the reason.

**To stop for good,** end what was left running too:

```sh
systemctl stop aw
sudo -u aw AW_HOME=/var/lib/agent-workspace aw serve --end-sessions
```

### When something is wrong

| You see | Likely cause |
|---|---|
| The page does not open, or has a certificate error | The name does not point to the server yet, or port 80 or 443 is closed. `journalctl -u caddy` says which |
| 502 from Caddy | `aw` is not running. `journalctl -u aw` says why |
| `aw` stops at once with `--docker-runtime` in the message | gVisor is not registered: step 2 |
| A session starts, then nothing happens | `ufw` without the `aw-out` rule: step 5 |
| A session ended as `interrupted` after a restart | Its `error` says why it could not go on, such as `the sandbox has stopped`. `journalctl -u aw` shows it, and so does `GET /v1/sessions/{id}` |

## What this setup does not do

- **It does not carry sessions through a restart of Docker or the server,** only through one of `aw`, and only shared ones.
- **It does not grow by itself.** [Sandboxes on AWS](aws-lambda.md) do.
- **It has one API key,** for everything. Give it to your application only, never to participants.

## How this page was checked

On 2026-12-26, on Ubuntu 24.04 inside a container that ran its own systemd, Docker, Caddy, `ufw` and gVisor: building from source, the service, a session through HTTPS, joining by a link and typing to the agent, the firewall with and without its rule, stopping, a crash, and a backup taken during a session. Shared sessions going on through a restart were checked on 2026-12-27 on a Mac, with Docker and with Apple's containers, not under systemd. The model provider was a stand-in, and Caddy used a certificate of its own. **Not yet checked on a rented server,** with a real name and certificate.
