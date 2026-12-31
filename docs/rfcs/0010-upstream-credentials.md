# RFC 0010: Upstream credentials: API keys, cloud providers and subscriptions

- **Status:** Draft
- **Created:** 2026-10-04
- **Component:** `internal/gateway`, `cmd/aw`
- **Related:** [RFC 0003](0003-model-gateway.md) (its open question on OAuth), [ADR 0004](../decisions/0004-enforce-boundaries-outside-the-harness.md), [ADR 0011](../decisions/0011-price-table-shared-with-agent-top.md), [RFC 0004](0004-platform-api-and-sdks.md) (tenants), [RFC 0006](0006-sandbox-network-policy.md) (the edge)

## Summary

Today the gateway forwards to one upstream with one Anthropic-style API key. This RFC lets
the owner of a session choose where model calls go and whose credential pays for them:
Anthropic's API, Amazon Bedrock, Google Vertex AI, Microsoft Foundry, any
Anthropic-compatible endpoint, or the owner's own Claude subscription.

The harness always sees the same thing: the Anthropic Messages API at the gateway. Behind
the gateway, an **upstream profile** names the provider, the credential and how to reach
it. Every kind is held and metered by the gateway, outside the sandbox, except one. A Claude
subscription cannot be: Anthropic's terms do not allow a third-party tool to store or relay
subscription credentials. So a subscription session works differently, and says so.

## Motivation

The owner sketched two ways the product is used:

```text
                         agent-workspace
                ┌───────────────┴───────────────┐
           Personal use                    Platform use
                │                               │
        the owner's own login         API or cloud-provider credentials
                │                               │
                ▼                               ▼
       Claude subscription            Anthropic API  or  Amazon Bedrock
                                       or  Google Vertex AI
```

Both are real needs:

- **Personal use.** Someone with a Claude subscription wants their own agents to run under
  it, not under a second, metered API bill.
- **Platform use.** A company already buys models through its cloud account (Bedrock,
  Vertex AI, Foundry), with its own contracts, regions and data rules. It cannot use
  agent-workspace unless the gateway reaches the provider it already pays.

Today neither works. The `--upstream` flag changes the base URL, and the credential is
always sent as `x-api-key`. That covers Anthropic and compatible endpoints such as DeepSeek
or a local model server, and nothing else.

## What the provider rules allow

Read on 2026-10-04 from Claude Code's
[legal and compliance page](https://code.claude.com/docs/en/legal-and-compliance). Not legal
advice. Confirm with Anthropic before building on anything here that depends on it.

| Rule | What it means for this design |
|---|---|
| Developers "may not collect, store, or intermediate Claude.ai credentials or session tokens", and sign-in "must complete through Anthropic's own flow" | The gateway must not hold or swap in a subscription token, the way it does an API key |
| An end user may sign in to "the unmodified Claude Code binary with their own Claude subscription, including where a platform hosts Claude Code" | Claude Code may sign in with the owner's subscription inside the sandbox, by Anthropic's own flow |
| Products that run Claude Code may not "pay for, resell, or intermediate Claude usage on their end users' behalf". Each end user authenticates with their own API key, subscription or cloud-provider credential, billed to them | A hosted deployment never pools one credential across tenants. Each owner brings their own |
| Customers may configure their own API keys or cloud credentials, for example in a secrets manager, for their own authorised users | Holding the owner's API key or cloud credential in the gateway, as today, is fine |
| Pro and Max usage limits "assume ordinary, individual usage of Claude Code and the Agent SDK" | A subscription suits one person's agents, not a fleet running all day |

Two consequences shape the rest of this RFC:

1. **The credential always belongs to the person being billed.** That is already how
   agent-workspace thinks ("the owner's credential"). In a hosted deployment the owner is a
   tenant, and the credential is that tenant's.
2. **A subscription is the one kind the gateway cannot hold.**

## Design

### The picture

```text
                          SANDBOX                     GATEWAY (aw)                 PROVIDER
                          ───────                     ────────────                 ────────
 kind: anthropic     ┐
 kind: compatible    │   Claude Code                  checks token, budget, clock
 kind: bedrock       ├─► Anthropic Messages API ────► picks the upstream profile ─► Anthropic, DeepSeek,
 kind: vertex        │   with a session token         adds the owner's credential   Bedrock, Vertex AI,
 kind: foundry       ┘                                translates if needed          Foundry
                                                      meters the reply

 kind: subscription      Claude Code, signed in       passes the request through ─► Anthropic
                         by Anthropic's own flow      untouched, counts tokens,
                         holds the owner's login      refuses when over budget
```

### D1. Upstream profiles

An upstream profile is owner configuration, not part of the manifest. A manifest is a
template that anyone may run. The credential belongs to whoever runs it.

```toml
# $AW_HOME/upstreams.toml
[upstream.anthropic]
kind = "anthropic"
key_env = "ANTHROPIC_API_KEY"

[upstream.deepseek]
kind = "compatible"
base_url = "https://api.deepseek.com/anthropic"
key_file = "~/.agent-workspace/deepseek.key"

[upstream.work-bedrock]
kind = "bedrock"
region = "us-east-1"
auth = "aws-default"            # the AWS SDK's usual chain: env, profile, SSO, role
models = { "claude-opus-5-5" = "us.anthropic.claude-opus-5-5-v1:0" }

[upstream.work-vertex]
kind = "vertex"
project = "my-project"
region = "us-east5"
auth = "google-default"         # Application Default Credentials

[upstream.me]
kind = "subscription"
```

```sh
aw run -f job.yaml --upstream-profile work-bedrock --prompt "..."
```

- `--upstream` and `AW_UPSTREAM_API_KEY` keep working. They make an unnamed profile of kind
  `anthropic`, or `compatible` when the URL is not Anthropic's.
- A secret is never written in the file itself. It is named: an environment variable, a
  file, or a cloud SDK's own credential chain. A secret store can be added as another
  source later.
- `models` maps the model id the harness asks for to the id the provider uses. The cloud
  providers name the same model differently. The left side is the start of the asked id, and
  the longest match wins, as in the price table, so a newer model needs no new line.
- `aw upstreams` lists the profiles and checks each one can authenticate, without printing
  any secret.

### D2. The front door does not change

The harness always talks to the gateway as if it were Anthropic's API. Claude Code keeps
`ANTHROPIC_BASE_URL` pointing at the edge, and nothing inside the sandbox changes when the
owner switches from Anthropic to Bedrock.

The alternative is to let Claude Code speak each cloud's own API (it has Bedrock and Vertex
modes, and settings to skip its own authentication behind a gateway). That would make every
harness need its own cloud modes, and change the sandbox's configuration per provider. One
front door keeps the harness and the sandbox the same, and puts the provider differences in
one place.

### D3. Each kind is an adapter behind the gateway

| Kind | Request changes | Authentication | Reply and metering |
|---|---|---|---|
| `anthropic` | None | `x-api-key` | SSE, as today |
| `compatible` | None | `x-api-key` | SSE, as today. Usage fields may be missing; see below |
| `openai` | OpenAI's Responses API, for agents that speak it ([RFC 0038](0038-openai-models-and-codex.md)) | `Authorization: Bearer` | SSE; the count comes with the last event |
| `vertex` | Model moves from the body to the URL (`…/publishers/anthropic/models/<model>:streamRawPredict`); body gains `"anthropic_version": "vertex-2023-10-16"` | A Google access token from the owner's credentials, refreshed by the gateway | SSE in the Messages format, so the existing meter works |
| `bedrock` | Model moves to the URL (`/model/<model>/invoke-with-response-stream`); body gains Bedrock's `anthropic_version` | AWS Signature V4 from the owner's AWS credentials, or a Bedrock API key | AWS event stream (`application/vnd.amazon.eventstream`), each chunk holding one Messages event. The gateway decodes it, meters it, and re-sends it to the harness as SSE |
| `foundry` | To be read from Microsoft's documentation | Azure credentials | To be read |
| `subscription` | None | Added by Claude Code itself; see D4 | SSE, metered by reading only |

The provider details in this table were read from AWS's and Anthropic's documentation on
2026-10-04 and have not been tried. Each adapter starts with a recorded real reply, used as
a test fixture, before any code depends on it.

The meter stays one piece: every adapter hands it Messages-API events. Only the Bedrock
adapter needs a decoder in front of it.

Pricing needs one change: the price is looked up from the model the reply reports, as now,
and the table already drops the `us.anthropic.` prefix. Vertex ids carry an `@` version
suffix, which the longest-prefix rule already handles.

### D4. A subscription session

The gateway does not hold, store or add a subscription credential. Instead:

1. The owner signs Claude Code in with their own account, by Anthropic's own sign-in flow.
   The login is kept in the session's persistent workspace (RFC 0009), so it is done once
   per workspace, not per session.
2. Claude Code sends its own credential on each request. The edge allows Anthropic's
   sign-in and API hosts for this session.
3. The gateway is in **pass-through** mode for this profile: it forwards the request
   unchanged, with the credential the harness sent, and reads the reply's usage. It never
   stores the credential or uses it for anything else.
4. Budgets still work. The gateway can refuse to forward a request, so a token budget, a
   clock and the kill switch all hold.
5. Cost is **notional**. A subscription has no per-token price, so the ledger records what
   the tokens would have cost at list price, marked `"notional": true`. A dollar budget on
   a subscription session limits that notional figure.

Whether a pass-through gateway counts as "intermediating" under Anthropic's terms is not
clear from the page. If it does, the fallback is that model calls go from the edge straight
to Anthropic, the gateway sees none of them, and the session records
`policy.unenforced: budget` and `policy.unenforced: metering`. The design question is
listed below, and is to be put to Anthropic before this kind is built.

This kind breaks ADR 0004's rule that the owner's credential never enters the sandbox. It
does so knowingly and visibly:

- The session records `upstream.credential_in_sandbox` at start.
- The kind is refused unless the owner turns it on in their own configuration.
- It is refused in a hosted deployment where one owner's sandbox could be reached by
  another tenant's participants (RFC 0005).
- An agent that reads untrusted content should not run on this kind. The credential is in
  the sandbox, and the edge's allow-list (Anthropic's hosts only) is what stops it leaving.

If accepted, this exception needs its own ADR.

### D5. Personal and platform use are not modes

There is no global switch. The two uses in the owner's sketch fall out of two facts:

| | Personal use | Platform use |
|---|---|---|
| Where it runs | One machine, one owner | A hosted deployment, many tenants (RFC 0004) |
| Kinds allowed | All six | `anthropic`, `compatible`, `bedrock`, `vertex`, `foundry`. `subscription` only if Anthropic confirms D4 is permitted there |
| Whose credential | The owner's | Each tenant's own. Never pooled, never one platform key for everyone |
| Who pays | The owner | Each tenant, directly to their provider |

A hosted deployment that wants to pay for its tenants' model usage and charge them for it
is reselling, which needs its own agreement with the provider. That is out of scope here.

### Ledger changes

| Event | Change |
|---|---|
| `session.created` | adds `upstream`: the profile name and kind, never the credential |
| `budget.consumed` | adds `upstream_kind`, and `notional: true` for a subscription |
| `upstream.credential_in_sandbox` | new, for a subscription session only |
| `gateway.rejected` | unchanged; a provider's own refusal (throttling, quota) is recorded with the provider's reason |

### Failure modes

| What happens | Result |
|---|---|
| The cloud credential has expired or cannot refresh | The request fails with the provider's reason; `aw upstreams` shows it before a session does |
| The model is not enabled in the cloud account or region | The provider's error is passed to the harness and recorded |
| A model id has no mapping for a cloud profile | Refused at session start, before anything runs |
| A subscription hits its plan's usage limit | Anthropic refuses; the session sees a provider error, recorded as such. This is a new way for a session to stop |
| A compatible endpoint omits usage fields | Tokens it does not report are not counted; the event carries `usage_incomplete` |

## Alternatives considered

- **Hold the subscription token in the gateway, like an API key.** The simplest and the
  most consistent with ADR 0004. Not permitted by Anthropic's terms as read on 2026-10-04.
- **A global personal or platform mode.** Easy to explain, but the real differences are
  which kinds are allowed and whose credential is used, and those are better as rules than
  as a switch.
- **Let the harness speak each cloud's API (D2's alternative).** Less translation in the
  gateway, at the cost of per-harness, per-provider sandbox configuration.
- **Use a general model router, such as LiteLLM, as the upstream.** It already speaks many
  providers. It would be one more service to run, and its supply chain has been attacked
  before. The gateway needs only a handful of adapters, all in the Messages format.

## Security considerations

- Cloud credentials are often far broader than model access: an AWS role may reach much
  more than Bedrock. The gateway holds them outside the sandbox, as it holds API keys
  today. Owners should give the gateway a role or key limited to model invocation, and
  `aw upstreams` should warn when it can tell that a credential is broader.
- The subscription kind puts a real credential in the sandbox (D4). Everything else in this
  RFC keeps ADR 0004's rule.
- Profile names and kinds are recorded. Credentials, tokens and signatures are never
  written to the ledger, the session folder or logs.
- In a hosted deployment, a profile is owned by a tenant and usable only by that tenant's
  sessions.

## Open questions

- **Is the pass-through gateway in D4 permitted?** To be asked of Anthropic before the
  subscription kind is built. If it is not, the fallback in D4 applies.
- **Does a long-lived token from `claude setup-token`, given to the sandbox by the owner,
  count as the owner's own sign-in?** It avoids a sign-in per workspace, but the token
  then passes through agent-workspace's configuration.
- **Foundry's request and reply format.** Not yet read.
- **Should a hosted deployment allow the subscription kind at all**, even if D4 is
  permitted? The usage-limit wording suggests it suits individuals, not tenants of a
  platform.
- **Order of adapters.** Recommendation: profiles first (with today's two kinds), then
  Vertex (same stream format), then Bedrock (needs the decoder), then Foundry, then the
  subscription kind once the first question is answered.

## Implementation status

Profiles are built for the `anthropic` and `compatible` kinds (D1, the first of the
adapters' order): `aw serve` reads `$AW_HOME/upstreams.toml` (or `--upstreams`), each
profile's key from the variable its `key_env` names, and a profile with no `key_env` sends
no key, for a model server on the same machine. A session names its profile in the create
request's `upstream`, or gets the default; an unknown profile, or one whose key is not set,
is refused before anything runs. `GET /v1/upstreams` lists the profiles and whether each
has its key, never the key, and `session.created` records the profile's name. `--upstream`
with `AW_UPSTREAM_API_KEY` still works, as a profile named `default`. `aw run` still takes
one upstream. The cloud kinds and the subscription kind are not built.

`models` is built, for both kinds (2026-12-28). A real run showed that it is needed before
the cloud kinds: DeepSeek serves `claude-opus-5-6` with `deepseek-v4-pro`, and its reply
repeats the asked name, so the call was charged Claude's price. The gateway now asks by the
provider's name, on `/v1/messages` and `/v1/messages/count_tokens`. The allowed models are
checked against the name the harness asks for. `model.request` records the other as
`sent_as`. The effort (RFC 0020) follows the name that is sent, so a model that is not Claude
gets none. In a fleet the server changes the name, since it has the profile. A name that
matches nothing goes on as it is. Not done: `aw run`, and a built-in list for providers we
know, which would put one provider's rules in the core.
