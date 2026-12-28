# What an agent's model calls say of its work

For [RFC 0007](../../docs/rfcs/0007-timeline-and-summary.md). Could the gateway, which sees every model call, tell what an agent did?

A stand-in model has each agent write `made.go`, then run `ls /workspace; echo no-such-test; exit 3`, then finish. It prints what each request says. Nothing is charged and no model key is needed.

```sh
make image
bench/timeline-traffic/run.sh     # about 10 seconds; writes one .log for each agent
```

## Round 1, 2026-12-28, in Docker

All five wrote the file. What each then told the model of the command, which failed with code 3:

| Agent | Writes files with | Shell | `is_error` | The code, in the text |
|---|---|---|---|---|
| Claude Code | `Write` | `Bash` | `true` | `Exit code 3`, first line |
| pi | `write` | `bash` | `true` | `Command exited with code 3`, last line |
| Kodelet | `apply_patch` | `bash` | `true` | `Command exited with status 3`, first line |
| goose | `write` | `shell` | left out | `Command exited with code 3`, last line |
| OpenCode | `write` | `bash` | left out | **nothing: it looks like a success** |

Also seen:

- Every request repeats the whole conversation, so a reader must pick out what is new.
- OpenCode first asks for a title, in a call that offers no tools.
- goose adds a `<turn-context>` block to the person's prompt. Claude Code adds messages with the role `system`, and the last message of a request may be one of those.

Set aside: two earlier runs, in which the script did not know Kodelet's `apply_patch`, and then left out the `timeout` its shell must have. The other four agents did the same in all three.
