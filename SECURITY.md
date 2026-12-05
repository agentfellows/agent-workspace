# Security

## Reporting a vulnerability

Please report it privately, through GitHub's **Report a vulnerability** button on this repository's Security tab, not in a public issue. Say what you found, how to reproduce it, and what an attacker could do with it. You will get an answer within a week, and credit in the fix's release notes if you want it.

Nothing is released yet, so fixes are made on `main` only.

## What is and is not a vulnerability

[The architecture](docs/architecture.md) says what a session's limits protect: your model key, the budget, the clock, the network and the files outside the workspace. A way for an agent to get around one of them is a vulnerability. The `none` sandbox isolates nothing, and a limit the ledger records as `policy.unenforced` is not enforced by that sandbox: neither is a vulnerability.
