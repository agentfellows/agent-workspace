# RFC 0038: OpenAI's models and Codex

- **Status:** Accepted 2026-12-31. All four steps are built, and not yet tried with a real key
- **Created:** 2026-12-31
- **Component:** `internal/gateway`, `internal/upstream`, `internal/session`, `internal/manifest`, `images/codex`
- **Related:** [RFC 0003](0003-model-gateway.md) (the gateway), [RFC 0010](0010-upstream-credentials.md) (upstream profiles), [RFC 0024](0024-sandbox-images.md) (images), [RFC 0028](0028-a-checked-shell-for-opencode-and-kodelet.md) (a checked shell), [RFC 0029](0029-built-in-tools-by-level.md) (built-in tools by level), [ADR 0011](../decisions/0011-price-table-shared-with-agent-top.md) (prices)

## Summary

An owner can give a session a model of OpenAI's, under the same budget, clock and record as any other. The gateway learns a second format, OpenAI's Responses API. Codex, OpenAI's open source coding agent, becomes the first agent to use it, and OpenCode the second.

## Motivation

The gateway counts what a session uses by reading the provider's answers, so it has to know their format. Today it knows Anthropic's Messages API. DeepSeek, Ollama and others offer that too. OpenAI does not, and Codex speaks only OpenAI's. So an owner whose contract is with OpenAI cannot use Agent Workspace.

## Design

```text
 Codex ──► edge ──► gateway ──► api.openai.com
                      │  POST /v1/responses only
                      │  puts in the owner's key
                      │  refuses what OpenAI would do by itself
                      └► reads the usage in the last event ─► budget, record
```

### 1. An upstream of kind `openai`

```toml
[upstream.openai]
kind = "openai"              # base_url is https://api.openai.com unless given
key_env = "OPENAI_API_KEY"
```

The key is sent as `Authorization: Bearer`. A session on such an upstream may call `POST /v1/responses` and `GET /v1/models`, and nothing else. A session on any other may not call `/v1/responses`. An agent that cannot speak the upstream's format is refused before a sandbox is made.

Only API keys are supported. A ChatGPT subscription is one person's, and is not to be lent.

### 2. Counting

The usage comes once, in the last event (`response.completed`, `response.incomplete` or `response.failed`):

| OpenAI's | Counted as |
|---|---|
| `input_tokens` less the two below | input |
| `input_tokens_details.cached_tokens` | cache read |
| `input_tokens_details.cache_write_tokens` | cache write |
| `output_tokens`, which includes reasoning | output |

Three things change the price:

- **`service_tier`** is set to `default`. The faster tier costs about twice as much.
- **A prompt cache of 12 hours** costs twice as much to write as the one of 30 minutes. A request that asks for it is refused. If OpenAI still reports such a write, it is counted at its own price.
- **A prompt over 272,000 tokens** has a higher price for the whole request: twice the input prices and 1.5 times the output price. That is the same for every model that has a second price, so it is a rule in the gateway, and the shared price table keeps its form.

Anthropic's count of the input comes first, OpenAI's only at the end. When an agent hangs up, the gateway stays on for up to 2 minutes, as it does today, and then charges a guess. The guess is the longest answer the request allowed, since OpenAI does not show how much the model has reasoned. The same goes for a stream that breaks off.

### 3. What OpenAI would do by itself

RFC 0003 has the reason. The gateway lets through only the fields, tools and conversation items it knows, so that something new of OpenAI's is refused until somebody has looked at it. The tools are `function`, `custom`, `local_shell`, `apply_patch`, `tool_search` (which looks through the request's own tools) and `namespace` (a group of these). Tools can also be given in the middle of the conversation, in an `additional_tools` or `tool_search_output` item, and are checked there too. It refuses web and file search, OpenAI's containers, computers and pictures, and MCP servers called by OpenAI. It also refuses:

- pictures and files by address or by the ID of a stored one;
- `previous_response_id`, `conversation` and `prompt`, which read what is stored in the owner's account;
- `background: true`, which goes on when the call is over.

`store` is set to `false`, so a session leaves nothing in the owner's account. Of the request's headers only a few go on, since some choose who is billed. Codex also describes itself and its machine in `client_metadata`, which the answer does not need, so that is taken out.

### 4. Codex

`images/codex` holds one fixed version of Codex (Apache 2.0, so it may be published) and `aw-codex`, which writes Codex's settings for the session into an empty folder and runs `codex exec --json`:

| Setting | Why |
|---|---|
| A provider of our own, at the gateway, with `wire_api = "responses"` and the session token from the environment | The owner's key stays outside |
| `web_search = "disabled"`, no apps, plugins or analytics | They go to OpenAI by themselves, and would be refused |
| No approval questions, and Codex's own sandbox off | Nobody is there to answer, and the session is already in a sandbox |
| Each tool service as an MCP server | As for the other agents |
| The workspace is trusted, in a session without limits | Else Codex asks a person about the folder, and does not read `AGENTS.md` |

A trusted project can bring settings of its own, in `.codex/config.toml`. It cannot change where the calls go. The model and the web search setting are given on Codex's command line, which comes before the project's settings. Without that, a project that turns web search on would have every call refused.

At a terminal, `aw-codex` opens Codex's own screen, so a session with it can be shared.

**Commands checked by a service** (`agent.commands.check`): Codex has hooks for this, but its guide says that a hook that fails or times out can let the tool run. So Codex's shell is turned off instead, and `aw-tool` offers a checked one, as for goose. A failure then takes the shell away, never the check.

**Built-in tools by level** (RFC 0029):

| Level | What Codex has |
|---|---|
| `none` | The session's tools. `apply_patch`, which writes files, has no setting that turns it off, so it is taken out of Codex's list of models |
| `files` | `apply_patch`, `view_image`, and a `read` of `aw-tool`'s, since Codex reads files with its shell |
| `shell` | All of its own |

At `none` and `files`, and with checked commands:

- **The settings are given on Codex's command line,** which comes after a project's own settings.
- **The workspace is not trusted.** A trusted project may bring hooks and MCP servers, which run commands that nobody checks. Codex then does not read the project's `AGENTS.md` by itself, so `aw-codex` gives it to Codex as the user's own. A person who opens such a session at a terminal is asked once about the folder.
- **There are no subagents,** since a project can define some with settings of their own.

Turning a setting off is not enforcement outside the agent, as for the other agents. A model that Codex does not know gets no `apply_patch`, so at `files` it can read files and not write them.

### 5. OpenCode with OpenAI's models

OpenCode has a provider for the Responses API. Its settings name that one when the session's upstream is of kind `openai`. goose, pi and Kodelet can follow the same way when someone needs them.

### On a fleet

The server has the key and the profile, and a worker has only the profile's name. So the server tells the worker the upstream's kind with each session, and the worker keeps it in the session's note for a restart.

### Prices

The table's OpenAI prices are from 2026-09-05. `gpt-5.6-sol` has gone up since, cache writes now cost money, and the GPT-6 models are missing. An unknown model is charged the highest price of all, so a budget holds but is used up too soon. The table is shared with agent-top (ADR 0011), so it is changed there first.

Done on 2026-12-31: agent-top 0.35.1 has the new prices, and so has this table.

## Steps

1. The gateway: the upstream kind, counting, prices, and what is refused.
2. Codex: its image, `aw-codex`, tool services, and an entry in the tests that run every agent.
3. Checked commands and tool levels for Codex.
4. OpenCode with OpenAI's models.

Each is checked with a stand-in for OpenAI. One session with a real key, for a few cents, comes at the end and on the maintainer's word.

## Alternatives considered

- **Translating between the two formats in the gateway,** so that any agent could use any model. Much larger, and a mistake in it would look like a bad model. The agents can speak either format themselves.
- **OpenAI's older format, Chat Completions.** More servers offer it, but Codex does not speak it. It can be added in the same way if a model server needs it.

## How it was checked so far

On 2026-12-31 Codex 0.180.0 ran in a container against a small stand-in for OpenAI, with a provider of its own in its settings. It sent everything to `POST /v1/responses` over plain HTTP, ran a command, and finished. It offered no web search with the setting above. It warned that it did not know the model `gpt-5.4`; which models it knows, and what it does without that, is to be looked at in step 2.

Step 1 was checked with tests against a stand-in, one for each thing above. The fields and types come from OpenAI's published types for Python, read on 2026-12-31. No agent can use such an upstream yet: a session that names one is refused, and says why. `agent.effort` is not sent to OpenAI's models yet. That comes with step 2.

Step 2 ran real sessions with Codex 0.180.0 in Docker against a stand-in, through the gateway: it made a file, was offered the one tool of a service that the session names, and tried to reach nothing else. For the models it knows from GPT-5.6 on, Codex gives its tools in the conversation (`additional_tools`), and has the model write small programs that call them. The programs run in the sandbox. A model it does not know, such as `gpt-5.4`, works too, with a warning. The effort levels a model takes are from the list in Codex.

Step 3 ran real sessions at each level, and one in which the service refused the command. A project that turned the shell, hooks and subagents on again, and brought an MCP server of its own, ran nothing at any level below `shell`. That was tried with `gpt-5.6-sol`, `gpt-5.5` and `gpt-5.4`.

Step 4 ran real sessions with OpenCode 1.19.6 against the stand-in, at each level and with checked commands. OpenCode gives GPT models `apply_patch` in place of `edit` and `write`. It sends the model's reasoning back encrypted, in the request, so it needs nothing kept in the owner's OpenAI account.

A first try with a real key, on 2026-12-31, used an account without credits. OpenAI answers that with status 200 and an error inside the stream, which the gateway recorded as a call that cost nothing, without the reason. It is now `model.failed`, with OpenAI's words. OpenCode also sent a `temperature` when naming a session, which `gpt-6-luna` refuses. It is now told not to.
