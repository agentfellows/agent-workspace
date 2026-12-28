# One line for 200 sessions

For [RFC 0035](../../docs/rfcs/0035-a-fleet-of-workers.md). In a fleet the worker calls the server, and the server sends its requests back down that one connection. Does that hold with 200 sessions on it?

Both ends are the real thing: the API of `aw serve`, and the Go SDK, unchanged. The line is a WebSocket with HTTP/2 inside it, from Go's standard library and the WebSocket package this project has already. `network.go` stands in for the internet, with a delay, a speed, cuts and silence. No model, no Docker and no key are needed.

```sh
go run ./bench/fleet-line                    # about a minute
go run ./bench/fleet-line -only silent       # one round
```

Each of 200 sessions writes an event every half second, and the server follows them all. The times say how old an event is when it arrives. `aw serve` looks for new events every quarter of a second, which is most of it.

## Round 2, 2026-12-28 ([`round-2.log`](round-2.log))

| Trial | Middle | 99 in 100 | |
|---|---|---|---|
| Near: the server calls the worker, as today | 144 ms | 269 ms | 200 connections |
| Near: one line | 145 ms | 270 ms | **No slower** |
| ... with a 200 MB answer beside it | 176 ms | 305 ms | |
| Far and slow: the server calls the worker | 224 ms | 350 ms | |
| Far and slow: one line | 277 ms | 364 ms | |
| ... with a 1 MB answer beside it | 441 ms | **1.9 s** | All wait behind what is on the wire |
| Cut 10 times in 5 seconds | 137 ms | 268 ms | A new line each time |
| Goes silent, with nobody told | 1.6 s | 4.3 s | Noticed after 4 s, 2 and 2 as set |
| 20 readers that stopped reading | 151 ms | 288 ms | They hold up only themselves |
| 100 sessions started while it is cut | 155 ms | 268 ms | Asked again 13 times, 100 made |

Near is 20 ms each way. Far and slow is 100 ms each way and half a megabyte a second.

**In every trial each event arrived once and in order.**

## What it means

- **The design holds.** One connection carries 200 sessions.
- **A large answer on a slow line delays the rest,** by about 2 seconds here. So a shared terminal needs a line of its own, as the RFC has it, and what an agent printed is better sent in pieces.
- **Asking again with the same key is enough** for starting a session over a line that breaks.

## Set aside

Round 1 ([`round-1.log`](round-1.log)): its silent trial let the traffic come back after 3 seconds, so the line broke on damaged data, and not because the silence was noticed. The other trials gave the same as in round 2.
