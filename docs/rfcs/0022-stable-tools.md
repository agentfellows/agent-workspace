# RFC 0022: Tools the provider can cache

- **Status:** Accepted · built (2026-11-22)
- **Created:** 2026-11-22
- **Component:** `internal/gateway`
- **Related:** [RFC 0003](0003-model-gateway.md) (the model gateway), [RFC 0020](0020-effort.md) (effort, the gateway's other change to a request), [RFC 0021](0021-kodelet-harness.md) (Kodelet)

## The problem

A harness sends its whole conversation again with every model call: its instructions, its tool definitions, and every message so far. Providers keep a prompt cache so that the repeated part costs a fraction of the input price: DeepSeek charges US$0.044 per million cached input tokens for deepseek-v4-pro, against US$1.32 for fresh ones. A cache reuses a request only when it starts with exactly the text of an earlier one.

Kodelet 0.8.32-beta writes the JSON schema of most of its tools with three keys in a different order on each request: in `apply_patch`, `bash`, `view_image` and `web_fetch`, the keys `$schema`, `additionalProperties` and `$id` follow the fixed `properties`, `required` and `type` in one of three rotations (`$schema`, `additionalProperties`, `$id`; `additionalProperties`, `$id`, `$schema`; `$id`, `$schema`, `additionalProperties`), as a small Go map's keys come out. The fields inside `properties` keep their order, and `reload_resources`, which has none of the three keys, never changed. Recorded requests showed the four tools changing order between calls of one session and between sessions, while its system prompt stayed the same. Everything after the first reordered key missed the cache, so on deepseek-v4-pro a task that wrote a file and ran one command cost US$0.0054 on Kodelet, against US$0.0031 on OpenCode, with about 2,900 of Kodelet's tokens charged as fresh input every time.

## The design

- **The gateway writes the tools in a stable form.** When a Messages request has `tools`, the gateway writes them again with the keys of every object in sorted order, before passing the request on. The tools keep their order, numbers keep the digits the harness wrote, and `<`, `>` and `&` are not escaped. Every other field of the request is kept as the harness sent it. Key order carries no meaning in JSON, so the model is told exactly the same tools; only their bytes become the same on every request.
- **It applies to every harness and every provider.** A harness whose tools were already stable sends the same bytes on every call before and after, so its cache is unchanged after the first call. The change is in the gateway, not in Kodelet's image, so any harness with the same habit is covered, and the session's record shows it.
- **The record says when it happened.** The `model.request` event carries `tools_sorted: true` when the gateway rewrote the tools.
- **A body that is not JSON, or has no tools, goes on as it is,** as with effort (RFC 0020).

## The result

Measured on 2026-11-22 with deepseek-v4-pro in Apple containers, six runs of each task on each harness after two uncounted warm-up runs, alternating which harness went first, medians:

| | Kodelet before | Kodelet after | OpenCode after |
|---|---|---|---|
| Two-sentence answer | US$0.00127 | US$0.00048 | US$0.00112 |
| Write a file, run `wc -l` | US$0.00536 | US$0.00176 | US$0.00349 |
| Fresh input tokens, file task | 2,910 | 302 | 370 |
| Correct | 12 of 12 | 12 of 12 | 12 of 12 |

Kodelet's first call now finds 2,944 of its 2,999 tokens cached on every run. OpenCode, pi and Kodelet were each run on qwen3:14b through Ollama with the change, and all completed.

## Not in this RFC

- **Sorting anything but the tools.** The system prompt is text with no keys to reorder, and the messages are the conversation as the harness keeps it, so they are passed on untouched.
- **Fixing Kodelet itself.** Its order comes from Kodelet; reporting it there would let Kodelet's own users benefit, and is for the owner to decide.
