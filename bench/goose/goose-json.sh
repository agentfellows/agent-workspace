#!/bin/sh
root=$(mktemp -d); mkdir -p $root/config; cp /t/json-config.yaml $root/config/config.yaml
ANTHROPIC_API_KEY=ollama GOOSE_PATH_ROOT=$root GOOSE_DISABLE_KEYRING=1 HOME=$root /g/goose run --no-session --max-turns 3 --output-format stream-json -t "$1"
