#!/bin/sh
# OpenCode once on a task, set as agent-workspace sets it at level none. $1 label, $2 task.
export OPENCODE_CONFIG_CONTENT=$(cat <<JSON
{"\$schema":"https://opencode.ai/config.json","autoupdate":false,"share":"disabled",
 "model":"anthropic/qwen3.5:9b","small_model":"anthropic/qwen3.5:9b",
 "provider":{"anthropic":{"options":{"baseURL":"http://host.docker.internal:${MODEL_PORT:-11434}/v1","apiKey":"ollama"},"models":{"qwen3.5:9b":{}}}},
 "mcp":{"desk":{"type":"remote","url":"http://host.docker.internal:18999/mcp","headers":{"X-Trial":"$1"},"enabled":true}},
 "permission":{"read":"deny","edit":"deny","glob":"deny","grep":"deny","list":"deny","bash":"deny","task":"deny","webfetch":"deny","websearch":"deny","lsp":"deny"}}
JSON
)
export OPENCODE_DISABLE_MODELS_FETCH=1 OPENCODE_DISABLE_DEFAULT_PLUGINS=1 OPENCODE_DISABLE_AUTOUPDATE=1 OPENCODE_DISABLE_LSP_DOWNLOAD=1 OPENCODE_DISABLE_SHARE=1 OPENCODE_DISABLE_PROJECT_CONFIG=1
cd /tmp && printf '%s' "$2" | opencode run --format json --auto
