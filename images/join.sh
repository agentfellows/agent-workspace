#!/bin/bash
# Makes one image name for both processors, from the two that publish.sh
# pushed as VERSION-amd64 and VERSION-arm64.
#
#   images/join.sh REGISTRY VERSION
set -euo pipefail
for name in edge claude-code-base opencode pi kodelet goose codex; do
  docker buildx imagetools create -t "$1/$name:$2" "$1/$name:$2-amd64" "$1/$name:$2-arm64"
done
