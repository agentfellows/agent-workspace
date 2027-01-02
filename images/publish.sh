#!/bin/bash
# Pushes the images `make image` built to a registry, for this machine's
# processor (RFC 0024). None holds Claude Code: `base` is what a released aw
# builds Claude Code's image on (RFC 0039).
#
#   images/publish.sh REGISTRY TAG [IMAGE...]
#
# The release job runs it once for each processor, then images/join.sh.
set -euo pipefail
registry=$1 tag=$2; shift 2
cd "$(dirname "$0")/.."
[ $# -gt 0 ] || set -- edge base opencode pi goose codex
source=https://github.com/agentfellows/agent-workspace
push() {
  local name=$1 from=agent-workspace/$1:latest
  # The label links the image to the repository on GitHub.
  echo "FROM $from" | docker build -q --provenance=false --label "org.opencontainers.image.source=$source" -t "$registry/$name:$tag" - >/dev/null
  docker push -q "$registry/$name:$tag"
}
jobs=()
for name; do push "$name" & jobs+=($!); done
rc=0
for j in "${jobs[@]}"; do wait "$j" || rc=1; done
exit $rc
