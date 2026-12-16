#!/bin/sh
# goose once on a task: the Anthropic API on Ollama, only the desk's tools. $1 label, $2 task.
set -e
root=$(mktemp -d); mkdir -p $root/config
cat > $root/config/config.yaml <<YAML
GOOSE_PROVIDER: anthropic
GOOSE_MODEL: qwen3.5:9b
ANTHROPIC_HOST: http://host.docker.internal:${MODEL_PORT:-11434}
GOOSE_MODE: auto
extensions:
  analyze:
    enabled: false
    type: platform
    name: analyze
    description: ""
  todo:
    enabled: false
    type: platform
    name: todo
    description: ""
  apps:
    enabled: false
    type: platform
    name: apps
    description: ""
  chatrecall:
    enabled: false
    type: platform
    name: chatrecall
    description: ""
  extensionmanager:
    enabled: false
    type: platform
    name: extensionmanager
    description: ""
  scheduler:
    enabled: false
    type: platform
    name: scheduler
    description: ""
  summon:
    enabled: false
    type: platform
    name: summon
    description: ""
  summarize:
    enabled: false
    type: platform
    name: summarize
    description: ""
  code_execution:
    enabled: false
    type: platform
    name: code_execution
    description: ""
  developer:
    enabled: false
    type: platform
    name: developer
    description: ""
  tom:
    enabled: false
    type: platform
    name: tom
    description: ""
  desk:
    enabled: true
    name: desk
    type: streamable_http
    uri: http://host.docker.internal:18999/mcp
    headers:
      X-Trial: "$1"
      Authorization: "Bearer \$AW_SESSION_TOKEN"
    env_keys: [AW_SESSION_TOKEN]
    timeout: 300
YAML
ANTHROPIC_API_KEY=ollama GOOSE_PATH_ROOT=$root GOOSE_DISABLE_KEYRING=1 HOME=$root /g/goose run --no-session --max-turns 20 --output-format stream-json -t "$2"
