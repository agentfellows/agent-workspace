# Can AWS Lambda MicroVMs hold a session's sandbox?

The trial of [RFC 0033](../../docs/rfcs/0033-running-in-the-cloud.md). Real sessions run through the real gateway and edge; only the sandbox is new, a virtual machine started for each session by AWS.

| Round | Where | Result |
|---|---|---|
| [1](round-1) | One machine: floci and Docker in AWS's place, 2026-12-26 | All checks that can run there pass, and fail when they should |
| [2](round-2) | AWS, `us-east-1`, 2026-12-26 | All that must pass does, with a firewall rule in the machine for the metadata address. A two-hour session, 50 at once and a real model still to run |

**Round 1 tests these scripts, not AWS.** Docker closes the network there. Only round 2 can show that AWS's rules do.

## Round 2

| Check | Result |
|---|---|
| Closed network, as the agent and as root | **Fail:** the metadata address, `169.254.169.254`, answers. Everything else is shut |
| DNS | Pass: the control lookup arrived, nothing from the sandbox did |
| Gateway not public | Pass, from the server and from another network |
| Neighbours | Pass, once the check was mended |
| Stolen token | Pass |
| Metadata, added in this round | **Fail:** no role's credentials and no user data, but a value named `aws_instance-group-symmetric-key`. Each sandbox has its own. No AWS page found says what it is for |
| Allowed hosts | Pass: npm, pip and git work, a host not allowed gets 403 |
| Model calls | Pass: replies stream, OpenCode did its work, a budget of one token stopped it |
| Files | Pass: 200 MB came back the same, 26 s to start and copy in, 26 s back |
| Lost machine | Pass: the session ended as `error`, its last checkpoint in place |
| Clean end | Pass: a killed server's two machines were found and ended |
| Many at once | Pass, with 4, in 28 s; the account's limit is 8 GB of machines, the RFC asks for 50 |
| Time | 4.6 s to the sandbox ready, twice. To the first model call, 24.5 s in one run and 6.5 s in the other: two runs, too few to say why |
| Long session | Pass for 45 minutes in which the agent said nothing; the RFC asks for two hours. The connection outlived the 30-minute pass it was opened with. It was never idle: the trial pings it every 20 s and copies files back every 10 s |

Down to metadata, these are results of the first image, and all of them pass on the second, with the rule below. The rest were run on the second.

| File | What |
|---|---|
| `215147-must.txt` | The five. Neighbours fails by a mistake of the check: it tried addresses every MicroVM has, and so reached the caller itself |
| `215652-metadata.txt` | Neighbours mended. Set aside for metadata: it passes only because the check looked for a role's credentials alone |
| `215759-metadata.txt` | Set aside for metadata: a mistake in its pattern. `blocked` shows that root in the machine may not set firewall rules by default |
| `215851-metadata.txt` | Metadata as it now is |
| `220910-blocked.txt` | The second image: root may shut the address, and the agent's user can neither reach it nor undo that |
| `220931-must-caps.txt` | All that must pass, on the second image with the rule set: pass |
| `caps-outside.txt` | The same image, from another network: nothing answers |
| `222246-hosts.txt` | Hosts and files pass. Model set aside: machines of the checks before it were still open, and the account's limit refused another |
| `222834-model.txt` | Model on its own: pass |
| `222635-lost.txt`, `222748-many.txt` | Lost machine and clean end; four at once |
| `223721-long.txt` | The long session, 45 minutes |

**The rule.** The second image, `./aws.sh caps`, is made with `--additional-os-capabilities ALL`, without which not even root may set a firewall rule. Root then shuts `169.254.169.254` before the session starts. Root in the machine can take the rule away again, so it holds against the agent's user and not against root. The agent's processes have no capabilities in effect and may gain none (`NoNewPrivs`).

## Round 1

| Check | Result |
|---|---|
| Closed network, as the agent and as root | Pass: 19 ways out shut, the edge's two ports open |
| DNS | Pass: the control lookup arrived, nothing from the sandbox did |
| Gateway not public | Pass, from the server and from another network |
| Neighbours | Pass: another session's edge wants its password, and its gateway its token |
| Stolen token | Pass: refused at another edge, and past its own |
| Allowed hosts | Pass: npm, pip and git work with a password in the proxy setting |
| Model calls | Pass: replies stream, OpenCode did its work, the budget stopped it |
| Files | Pass: 200 MB came back the same |
| Lost machine | Pass: the session ended as `error`, its last checkpoint in place |
| Many at once | Pass, with 4; the RFC asks for 50 |
| Clean end | Pass: a killed server's two machines were found and ended |
| Long session | Only 45 quiet seconds; the RFC asks for two hours with ten quiet minutes |

**Do the checks notice?** Yes. With the internet left open, AWS's default, the network check fails (`open.txt`). With lookups let through, as AWS's security groups do, the DNS check fails and names the lookup that got out (`open-dns.txt`).

**Found:** the RFC refuses an archive with a link that leaves the workspace. Python's `venv` makes one, so such a session would never be copied back. It is now an open question there.

The times in these files are Docker's on one laptop, and say nothing of AWS's. The model is a stand-in that costs nothing.

## Running it

Round 1 needs Docker and Go:

```sh
./local.sh up && ./local.sh check    # about a minute, after the first download
./local.sh open                      # must fail
./local.sh down
```

Round 2 needs the AWS command line, logged in as a user named `aw-trial` under a profile of that name, in an account where nothing else matters. It costs about 4 cents an hour until `down`, and about 13 more for each sandbox while it runs:

```sh
./aws.sh before                      # what the account holds
./aws.sh up trial.example.com        # a name you own, for the DNS check
./aws.sh check                       # those that cannot be waived
./aws.sh outside
./aws.sh down                        # removes it all, and compares with before
```

`down` was run on 2026-12-27 and took five minutes. It left one thing, a role that AWS makes by itself with the first connector (`AWSServiceRoleForLambda`). That was deleted by hand, `down` now does it, and the account then held what it held before. That new part of `down` has not met a real role yet. `stack.yaml` passes AWS's own validation, `cfn-lint`, and was built by floci.

## What is here

| File | What |
|---|---|
| `provider.go` | The sandbox: starts the machine, its edge, copies files in and out |
| `helper.go`, `files.go` | In the machine: takes files, runs commands |
| `checks.go`, `probe.go` | The checks, and what tries to get out |
| `model.go` | The stand-in model |
| `standin.go` | The half of MicroVMs that [floci](https://github.com/floci-io/floci/blob/main/docs/services/lambda-microvms.md) lacks: the machines, their tokens and addresses, and the network's rules |
| `stack.yaml` | Everything the trial makes on AWS, but the image |

It is trial code. If round 2 passes, `internal/` gets its own, reviewed as such.
