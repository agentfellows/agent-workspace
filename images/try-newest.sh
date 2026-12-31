#!/bin/bash
# Tries the newest release of each agent, when it is newer than ours: builds
# its image and runs a session with it against a stand-in model (RFC 0024).
# Prints a table, or nothing when all are up to date. It changes no file here,
# and exits 0 also when an agent fails: the table says so.
#
#   images/try-newest.sh [AGENT...]
#
# Needs Docker, Go, curl and jq.
set -euo pipefail
cd "$(dirname "$0")/.."
[ $# -gt 0 ] || set -- claude-code opencode pi kodelet goose codex
make aw-tool aw-shim edge-image >&2
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp -R images "$work/images"

# try AGENT writes its row, if it has one.
try() {
  local name=$1 image=aw-newest/$1:trial said ours newest result
  if ! said=$("$work/images/versions.sh" "$name" 2>&1); then
    # From npm or GitHub: kept to one short line, as code.
    said=$(tr -d '`|' <<<"$said" | tail -1 | cut -c1-200)
    echo "| $name | | | could not be looked up: \`$said\` |" >"$work/$name.row"
    return
  fi
  read -r _ ours newest <<<"$said"
  [ "$ours" != "$newest" ] || return 0
  if ! docker build -t "$image" -f "$work/images/$name/Dockerfile" "$work/images" >"$work/$name.log" 2>&1; then
    result="**its image does not build**"
  elif ! AW_TEST_AGENTS="$name=$image" go test -count=1 ./internal/session -run 'TestAgents$' >"$work/$name.log" 2>&1; then
    result="**fails**"
  elif [ "$name" = goose ] && ! AW_TEST_GOOSE_IMAGE=$image go test -count=1 ./cmd/aw-tool -run TestGooseImageTools >"$work/$name.log" 2>&1; then
    result="**offers other tools**"
  else
    result=passes
  fi
  docker rmi "$image" >/dev/null 2>&1 || true
  echo "| $name | $ours | $newest | $result |" >"$work/$name.row"
  [ "$result" = passes ] || { echo "== $name $newest"; tail -60 "$work/$name.log"; } >&2
}

# Two at a time: each downloads and unpacks an agent.
while [ $# -gt 0 ]; do
  try "$1" &
  [ $# -lt 2 ] || try "$2" &
  wait
  shift; [ $# = 0 ] || shift
done
if ls "$work"/*.row >/dev/null 2>&1; then
  echo "| Agent | Ours | Newest | A session with it |"
  echo "|---|---|---|---|"
  cat "$work"/*.row
fi
