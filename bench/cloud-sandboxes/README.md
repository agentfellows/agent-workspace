# Can AWS Lambda MicroVMs hold a session's sandbox?

The trial of [RFC 0033](../../docs/rfcs/0033-running-in-the-cloud.md). Real sessions run through the real gateway and edge; only the sandbox is new, a virtual machine started for each session by AWS.

| Round | Where | Result |
|---|---|---|
| [1](round-1) | One machine: floci and Docker in AWS's place, 2026-12-26 | All checks that can run there pass, and fail when they should |
| 2 | AWS | Not run yet |

**Round 1 tests these scripts, not AWS.** Docker closes the network there. Only round 2 can show that AWS's rules do.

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
./aws.sh check                       # the five that cannot be waived
./aws.sh outside
./aws.sh down                        # removes it all, and compares with before
```

`aws.sh` has not been run past `before`. `stack.yaml` passes AWS's own validation, `cfn-lint`, and was built by floci.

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
