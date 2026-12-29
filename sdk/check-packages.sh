#!/bin/bash
# Builds the packages of the TypeScript and Python SDKs, installs them in empty
# folders as anybody would, and uses them against a real `aw serve`. What is
# missing from a package shows here, and not in the SDKs' own tests.
#
# usage: sdk/check-packages.sh [folder to leave the packages in]
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
out=${1:-$work/packages}
mkdir -p "$out"
out=$(cd "$out" && pwd)

python3 - "$root" <<'PY'
import json, sys, tomllib
root = sys.argv[1]
npm = json.load(open(f"{root}/sdk/typescript/package.json"))["version"]
with open(f"{root}/sdk/python/pyproject.toml", "rb") as f:
    pypi = tomllib.load(f)["project"]["version"]
if npm != pypi or f"\n## {npm}" not in open(f"{root}/CHANGELOG.md").read():
    sys.exit(f"the versions differ, or CHANGELOG.md has none: npm {npm}, PyPI {pypi}")
print("version", npm)
PY

typescript() {
  cd "$root/sdk/typescript"
  npm ci --ignore-scripts --silent
  npm pack --silent --pack-destination "$out" >/dev/null
  mkdir "$work/node" && cd "$work/node"
  echo '{"private": true, "type": "module"}' >package.json
  npm install --silent --ignore-scripts "$out"/agentfellows-agent-workspace-*.tgz typescript@5.9.3
  cat >try.ts <<'TS'
import { Client, readWebhook, type Session } from "@agentfellows/agent-workspace";

const [url, key] = process.argv.slice(2) as [string, string];
const client = new Client(url, key);
const manifest = "version: 1\nname: check\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n";
const { id } = await client.createSession({ manifest, prompt: "hello" });
const session: Session = await client.wait(id);
if (session.outcome !== "completed" || typeof readWebhook !== "function") throw new Error(JSON.stringify(session));
console.log("the npm package works:", session.outcome);
TS
  # The types a user's editor and compiler see, with strict settings.
  echo 'declare const process: { argv: string[] };' >process.d.ts
  echo '{"compilerOptions": {"strict": true, "target": "ES2022", "module": "NodeNext", "types": [],
    "lib": ["ES2022", "DOM", "DOM.AsyncIterable"]}}' >tsconfig.json
  npx tsc
  (cd "$root" && go build -o "$work/testservice" ./internal/testservice)
  mkfifo hold
  (cd "$root" && exec "$work/testservice") <hold >service.json & # it builds aw, so it runs there
  service=$!
  exec 9>hold # the service stops when this closes
  until [ -s service.json ]; do
    kill -0 $service || return 1
    sleep 0.1
  done
  address=$(python3 -c 'import json; s = json.load(open("service.json")); print(s["url"], s["key"])')
  node try.js $address
  exec 9>&-
  wait
}

python() {
  python3 -m venv "$work/build"
  "$work/build/bin/pip" install --quiet --disable-pip-version-check build==1.3.0 twine==6.2.0
  "$work/build/bin/python" -m build --outdir "$out" "$root/sdk/python" >"$work/build.log" 2>&1 || { cat "$work/build.log"; return 1; }
  "$work/build/bin/twine" check --strict "$out"/agentfellows_workspace-*
  python3 -m venv "$work/python"
  "$work/python/bin/pip" install --quiet --disable-pip-version-check "$out"/agentfellows_workspace-*.whl
  # The sample application, with the installed package.
  cd "$root"
  AW_TEST_PYTHON="$work/python/bin/python" go test -count=1 -v -run '^TestTheSampleApplication$' ./internal/controlplane >"$work/sample.log" 2>&1 || { cat "$work/sample.log"; return 1; }
  grep -q '^--- PASS: TestTheSampleApplication' "$work/sample.log" || { cat "$work/sample.log"; return 1; }
  echo "the PyPI package works: the sample application passed its test"
}

# `if` and `||` would switch off `set -e` inside a function, so each runs by itself.
(typescript) & ts=$!
(python) & py=$!
bad=0
wait $ts || bad=1
wait $py || bad=1
[ $bad = 0 ] || { echo "a package does not work"; exit 1; }
ls -l "$out"
