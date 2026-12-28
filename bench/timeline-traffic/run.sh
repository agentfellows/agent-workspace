#!/bin/bash
# Runs the five agents side by side against the stand-in model, from the
# repository's root. Needs Docker and the images of `make image`.
set -eu
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/model" ./bench/timeline-traffic
go build -o "$tmp/aw" ./cmd/aw
one() {
  dir=$tmp/$1 log=bench/timeline-traffic/$1.log
  mkdir "$dir"
  "$tmp/model" -out "$dir" >"$log" &
  model=$!
  until [ -s "$dir/port" ]; do sleep 0.1; done
  cat >"$dir/m.yaml" <<YAML
version: 1
name: timeline-traffic
duration: 60s
workspace: {image: "agent-workspace/$1:latest"}
agent: {harnesses: [$1], model: claude-sonnet-5, permissions: {mode: full}}
budget: {tokens: 500000}
network: {egress: deny}
YAML
  AW_HOME=$dir/home AW_UPSTREAM_API_KEY=stand-in "$tmp/aw" run -f "$dir/m.yaml" \
    --upstream "http://127.0.0.1:$(cat "$dir/port")" --prompt "Please make a file" </dev/null >"$dir/out" 2>&1 || true
  kill $model
  echo "$1: made.go $(find "$dir/home/sessions" -name made.go | grep -q . && echo made || echo missing)"
}
for h in claude-code opencode pi kodelet goose; do one $h & done
wait
