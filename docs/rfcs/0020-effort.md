# RFC 0020: How hard the model thinks

- **Status:** Accepted · built (2026-11-16)
- **Created:** 2026-11-16
- **Component:** `internal/manifest`, `internal/gateway`, `internal/session`
- **Related:** [RFC 0003](0003-model-gateway.md) (the model gateway), [RFC 0011](0011-harness-settings.md) (harness settings), [RFC 0019](0019-talk-sessions.md) (talk sessions)

## The problem

An owner can pin the model a session uses, but not how hard it thinks. Claude's current models no longer take a thinking budget; how much they think, and so what a session costs and how long a reply takes, is set by one field of each request, `output_config.effort`: `low`, `medium`, `high`, `xhigh` or `max`. Each harness picks its own: Claude Code sends a high effort by default, OpenCode and pi send whatever their configuration says, and a talk session sends none. An owner who wants a quick, cheap assistant, or a slow, careful planner, has no say.

## The design

The manifest gains one field:

```yaml
agent:
  model: claude-opus-5-5
  effort: medium
```

- `agent.effort` is one of `low`, `medium`, `high`, `xhigh` or `max`, the Messages API's own words. Empty, as before, leaves the request as the harness sent it.
- **The gateway applies it, not the harness.** Every model request passes through the session's gateway, whatever the harness, a talk session included. When `agent.effort` is set, the gateway writes it into the request's `output_config.effort` before passing the request on, and keeps every other field as the harness sent it. A harness that set its own effort is overruled: the manifest is the owner's word. This is ADR 0004's rule: what is enforced is enforced outside the harness.
- **Only a model that accepts the field is sent it.** An older Claude model refuses the field, and a model that is not Claude does not know it; both are sent the request as it was. Some models accept fewer levels: Claude Opus 4.6 and Sonnet 4.6 have no `xhigh`, Claude Opus 4.5 has neither `xhigh` nor `max`. Such a model is sent the nearest level below the one asked for. The table is in `internal/gateway/effort.go`, by model id prefix.
- **The record says what was sent.** The `model.request` event carries `effort` when the gateway set it.

## Not in this RFC

- **Turning thinking off.** Claude's current models think on every request; effort is the only control. A lower effort is the way to a lighter, cheaper reply.
- **Effort for a provider that is not Anthropic's.** A model served through an Anthropic-compatible endpoint is sent nothing unless its id is in the table.
- **Changing effort within a session.** One session, one effort. Changing it mid-conversation would also cost the cached prompt.
