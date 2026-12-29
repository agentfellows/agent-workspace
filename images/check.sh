#!/bin/bash
# Tries the images as a released aw uses them: pushes them to a registry on
# this machine, removes them, and starts a sandbox from each. Run `make image`
# first. Needs Docker and Go. It removes what it made.
set -euo pipefail
cd "$(dirname "$0")/.."
name=aw-check-registry release=0.0.0
tidy() {
  rc=$?
  docker rm -f $name >/dev/null 2>&1 || true
  docker images --format '{{.Repository}}:{{.Tag}}' | grep -E "^127.0.0.1:[0-9]+/aw-check/|^agent-workspace/claude-code:$release\$" | xargs -r docker rmi >/dev/null || true
  exit $rc
}
trap tidy EXIT
# On the loopback of the machine Docker runs in, which on a Mac is not the Mac.
address=127.0.0.1:5077
docker run -d --name $name --network host -e REGISTRY_HTTP_ADDR=$address registry:2 >/dev/null
registry=$address/aw-check
for _ in $(seq 30); do docker exec $name wget -qO- "http://$address/v2/" >/dev/null 2>&1 && break; sleep 0.5; done
images/publish.sh "$registry" $release
docker images --format '{{.Repository}}:{{.Tag}}' | grep "^$registry/" | xargs docker rmi >/dev/null
AW_TEST_IMAGE_REGISTRY=$registry AW_TEST_IMAGE_RELEASE=$release go test -count=1 ./internal/sandbox -run TestPublishedImages -v
