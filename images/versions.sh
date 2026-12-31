#!/bin/bash
# Compares the version of each agent an image installs with the agent's newest
# release (RFC 0024).
#
#   images/versions.sh        prints a line for each: agent, ours, newest
#   images/versions.sh pi     writes pi's newest version into its Dockerfile
#
# Needs curl and jq. GH_TOKEN, if set, is used to ask GitHub.
set -euo pipefail
cd "$(dirname "$0")"

# github PATH asks GitHub's API.
github() {
  if [ -n "${GH_TOKEN:-}" ]; then
    curl -fsSL -H "Authorization: Bearer $GH_TOKEN" "https://api.github.com/$1"
  else
    curl -fsSL "https://api.github.com/$1"
  fi
}

# npm_newest PACKAGE prints its newest version. A package marked deprecated has
# moved or ended: it would look up to date for ever, so that is an error.
npm_newest() {
  local about notice
  about=$(curl -fsSL "https://registry.npmjs.org/$1/latest")
  notice=$(jq -r '.deprecated // empty' <<<"$about")
  if [ -n "$notice" ]; then
    echo "$1 is deprecated on npm: $notice" >&2
    return 1
  fi
  jq -er .version <<<"$about"
}

# look NAME sets file, ours, newest and, for goose, release.
look() {
  local package
  file=$1/Dockerfile
  case $1 in
  claude-code | opencode | pi | codex)
    package=$(sed -n 's/^RUN npm install -g \(.*\)@[^@]*$/\1/p' "$file")
    ours=$(sed -n 's/^RUN npm install -g .*@\([^@]*\)$/\1/p' "$file")
    newest=$(npm_newest "$package")
    ;;
  kodelet | goose)
    ours=$(sed -n 's/^ARG [A-Z]*_VERSION=//p' "$file")
    package=$(sed -n 's|.*https://github.com/\([^/]*/[^/]*\)/releases/.*|\1|p' "$file")
    release=$(github "repos/$package/releases/latest")
    newest=$(jq -er '.tag_name | ltrimstr("v")' <<<"$release")
    ;;
  *)
    echo "no agent named $1" >&2
    return 1
    ;;
  esac
  # It goes into a file that is then run.
  [[ $newest =~ ^[0-9][0-9A-Za-z.-]*$ ]] || { echo "$1: odd version: $newest" >&2; return 1; }
}

# put OLD NEW replaces the pattern OLD, which the file must hold.
put() {
  grep -q -- "$1" "$file" || { echo "$file does not hold $1" >&2; return 1; }
  sed "s|$1|$2|" "$file" >"$file.new"
  cat "$file.new" >"$file"
  rm "$file.new"
}

if [ $# = 0 ]; then
  for name in claude-code opencode pi kodelet goose codex; do
    look $name
    echo "$name $ours $newest"
  done
  exit
fi

look "$1"
case $1 in
kodelet | goose) put "_VERSION=$ours" "_VERSION=$newest" ;;
*) put "@$ours" "@$newest" ;;
esac
if [ "$1" = goose ]; then
  # GitHub's own SHA-256 of each file: goose publishes no checksums.
  for pair in ARM64:aarch64 AMD64:x86_64; do
    sum=$(jq -er --arg f "goose-${pair#*:}-unknown-linux-musl.tar.gz" '.assets[] | select(.name == $f) | .digest | ltrimstr("sha256:")' <<<"$release")
    [[ $sum =~ ^[0-9a-f]{64}$ ]] || { echo "goose: odd checksum: $sum" >&2; exit 1; }
    put "_${pair%:*}=[0-9a-f]*" "_${pair%:*}=$sum"
  done
fi
echo "$1 $ours $newest"
