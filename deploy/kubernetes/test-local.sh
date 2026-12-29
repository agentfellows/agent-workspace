#!/bin/bash
# Runs fleet.yaml in a throwaway Kubernetes (k3s) inside Docker, with a
# stand-in for the model, and removes it all again. Needs Docker Desktop, and
# the images first: make image aw-image
set -euo pipefail
cd "$(dirname "$0")/../.."
name=aw-k3s-test
work=$(mktemp -d)
model=
clean() {
  [ -z "$model" ] || kill "$model" 2>/dev/null || true
  docker rm -f -v $name >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap clean EXIT
step() { echo "[$SECONDS s] $*"; }
k() { docker exec -i $name kubectl -n agent-workspace "$@"; }

go build -o "$work/model" ./bench/timeline-traffic
"$work/model" -out "$work" >"$work/model.log" 2>&1 &
model=$!
disown
cluster() {
  docker rm -f -v $name >/dev/null 2>&1 || true
  docker run -d --name $name --privileged --add-host host.docker.internal:host-gateway --tmpfs /run --tmpfs /var/run rancher/k3s:v1.34.1-k3s1 \
    server --disable=traefik,servicelb,metrics-server >/dev/null
  until docker exec $name kubectl get node 2>/dev/null | grep -q ' Ready'; do
    [ "$(docker inspect -f '{{.State.Running}}' $name)" = true ] || return 1
    sleep 1
  done
}
# k3s stops now and then as it starts, when the machine's cgroups are not ready.
cluster || cluster || cluster || { docker logs --tail 5 $name; echo "FAIL: the cluster does not start"; exit 1; }
step "the cluster is up"
docker save agent-workspace/aw:latest docker:28-dind postgres:18-alpine | docker exec -i $name ctr -n k8s.io images import - >/dev/null
step "it has the images"

host=$(docker exec $name cat /etc/hosts | awk '/host.docker.internal/ && $1 !~ /:/ {print $1; exit}')
server=aw-fleet.agent-workspace.svc
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 -subj /CN=$server \
  -addext "subjectAltName=DNS:$server" -keyout "$work/tls.key" -out "$work/tls.crt" 2>/dev/null
docker exec -i $name kubectl create namespace agent-workspace >/dev/null
docker cp -q "$work/tls.key" $name:/tls.key
docker cp -q "$work/tls.crt" $name:/tls.crt
k create secret tls aw-fleet-tls --cert=/tls.crt --key=/tls.key
k create secret generic aw-fleet --from-literal=AW_API_KEY=test-key --from-literal=AW_UPSTREAM_API_KEY=sk-only-on-server \
  --from-literal=AW_DATABASE_URL=postgres://postgres:test@db/postgres
k run db --image=postgres:18-alpine --image-pull-policy=IfNotPresent --env=POSTGRES_PASSWORD=test --port=5432 --expose >/dev/null
k wait --for=condition=Ready pod/db --timeout=60s >/dev/null
until k exec db -- pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; do sleep 1; done
sed -e "s#--public-url=https://fleet.example.com.*#--public-url=https://$server#" \
  -e "/--public-url/a\\
            - --upstream=http://$host:$(cat "$work/port")" deploy/kubernetes/fleet.yaml >"$work/fleet.yaml"
k apply -f - <"$work/fleet.yaml"
k rollout status deployment/aw-fleet --timeout=90s
k wait --for=condition=Ready pod/aw-worker-0 pod/aw-worker-1 --timeout=120s
step "the server and the workers are up"

for i in 0 1; do # both at once
  (
    docker save agent-workspace/edge:latest agent-workspace/opencode:latest |
      k exec -i aw-worker-$i -c docker -- docker --host=unix:///run/aw/docker.sock load >/dev/null
    code=$(k exec deployment/aw-fleet -- env AW_FLEET=https://$server AW_FLEET_ROOT_CERT=/tls/tls.crt aw fleet join-code | awk '/aw worker join/{print $5}')
    k exec -i aw-worker-$i -c worker -- sh -c "cat >/tmp/root.crt && aw worker join --root-cert /tmp/root.crt https://$server $code" <"$work/tls.crt"
  ) &
done
wait
step "both have joined"
fleet() { k exec deployment/aw-fleet -- env AW_FLEET=https://$server AW_FLEET_ROOT_CERT=/tls/tls.crt aw fleet "$@"; }
until [ "$(fleet workers | grep -c ' online ')" = 2 ]; do sleep 1; done
fleet workers

cat >"$work/session.json" <<'J'
{"prompt": "hi", "manifest": "version: 1\nname: on-kubernetes\nduration: 60s\nagent: {harnesses: [opencode], model: claude-sonnet-5}\nbudget: {tokens: 500000}\nnetwork: {egress: deny}\n"}
J
api() { k exec -i deployment/aw-fleet -- wget -qO- --no-check-certificate --header "Authorization: Bearer test-key" "$@"; }
body=$(cat "$work/session.json")
for _ in 1 2 3 4; do api --post-data "$body" https://127.0.0.1:7272/v1/sessions >/dev/null; done
for _ in $(seq 60); do
  list=$(api https://127.0.0.1:7272/v1/sessions)
  [ "$(grep -o '"status":"ended"' <<<"$list" | wc -l)" -eq 4 ] && break
  sleep 1
done
step "the sessions have ended"
grep -o '"outcome":"[a-z_]*"\|"error":"[^"]*"\|"tokens":[0-9]*' <<<"$list" | sort | uniq -c
fleet workers | awk 'NR>1{print $1, $2}'
[ "$(grep -o '"outcome":"completed"' <<<"$list" | wc -l)" -eq 4 ] || { k logs aw-worker-0 -c worker; echo FAIL; exit 1; }

# A worker's pod is replaced: it is the same worker, with no new code.
k delete pod aw-worker-0 --wait=true >/dev/null
k wait --for=condition=Ready pod/aw-worker-0 --timeout=90s >/dev/null
until [ "$(fleet workers | grep -c ' online ')" = 2 ]; do sleep 1; done
step "a replaced worker is back"
if k exec aw-worker-0 -c worker -- grep -r sk-only-on-server /var/lib/agent-workspace; then echo "FAIL: a worker has the model key"; exit 1; fi
echo PASS
