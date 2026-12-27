#!/bin/bash
# Rehearses `aw serve --sandbox lambda` on this computer, for nothing: floci
# answers for AWS, and the stand-in of bench/cloud-sandboxes starts a Docker
# container for each machine. It tests our code. It says nothing of AWS's own
# network, which only AWS can show. Needs Docker and Go.
#
#   ./test-local.sh          all of it, then removes what it made
#   ./test-local.sh keep     leaves it running, to look at
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/../.." && pwd)
name=aw-lambda-local; net=$name-private; self=10.42.3.20; server=10.42.1.10; stack=agent-workspace
arch=$(docker version --format '{{.Server.Arch}}'); tmp=$(mktemp -d)
gone() {
  docker ps -aq --filter "network=$net" | xargs -r docker rm -f >/dev/null
  docker network rm $net >/dev/null 2>&1 || true
}
tidy() { rc=$?; [ "${1:-}" = keep ] || { gone; rm -rf "$tmp"; }; exit $rc; }
gone; trap 'tidy "${1:-}"' EXIT
label=(--label "$name=1")

# What the server and the machines run, side by side.
build() { (cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go "$@"); }
build build -o "$tmp/standin" ./bench/cloud-sandboxes & w1=$!
build build -o "$tmp/" ./cmd/aw ./deploy/aws/rehearse & w2=$!
build test -c -o "$tmp/sandbox.test" ./internal/sandbox & w3=$!
(GOARCH=$arch "$here/setup.sh" context opencode "$tmp/context" && docker build -q -t $name/opencode "$tmp/context" >/dev/null) & w4=$!
for w in "$w1" "$w2" "$w3" "$w4"; do wait "$w"; done

docker network create "${label[@]}" --subnet 10.42.0.0/16 $net >/dev/null
docker run -d --name $name-floci "${label[@]}" --network $net --ip 10.42.3.21 floci/floci:2.7.0 >/dev/null
docker run -d --name $name-standin "${label[@]}" --network $net --ip $self -v /var/run/docker.sock:/var/run/docker.sock -v "$tmp/standin:/standin:ro" \
  -e STANDIN_FLOCI=http://10.42.3.21:4566 -e STANDIN_NETWORK=$net -e STANDIN_IMAGE=$name/opencode -e STANDIN_SERVER_IP=$server \
  -e STANDIN_IP=$self -e STANDIN_CAPS=NET_ADMIN -e STANDIN_SCHEME=http:// docker:29-cli /standin standin >/dev/null
docker run -d --name $name-server "${label[@]}" --network $net --ip $server -v "$tmp:/aw:ro" -v "$here/stack.yaml:/stack.yaml:ro" \
  -e AWS_ENDPOINT_URL=http://$self:4566 -e AWS_ACCESS_KEY_ID=test -e AWS_SECRET_ACCESS_KEY=test -e AWS_REGION=us-east-1 -e AWS_PAGER= \
  --entrypoint sleep amazon/aws-cli:2.44.8 infinity >/dev/null
on() { docker exec $name-server "$@"; }
for _ in $(seq 60); do on aws sts get-caller-identity >/dev/null 2>&1 && break; sleep 1; done

# The same file AWS is given.
on aws cloudformation create-stack --stack-name $stack --template-body file:///stack.yaml --capabilities CAPABILITY_IAM >/dev/null
output() { on aws cloudformation describe-stacks --stack-name $stack --query "Stacks[0].Outputs[?OutputKey=='$1'].OutputValue" --output text; }
until [ "$(on aws cloudformation describe-stacks --stack-name $stack --query 'Stacks[0].StackStatus' --output text)" = CREATE_COMPLETE ]; do sleep 1; done
image=$(on aws lambda-microvms create-microvm-image --name $stack-opencode --code-artifact "uri=s3://$(output Bucket)/x.zip" \
  --base-image-arn arn:aws:lambda:us-east-1:aws:microvm-image:al2023-1 --build-role-arn "$(output BuildRole)" --query imageArn --output text)
settings=(-e "AW_LAMBDA_IMAGES=${image%-opencode}" -e "AW_LAMBDA_CONNECTOR=$(output Connector)" -e "AW_LAMBDA_SERVER_IP=$server"
  -e AW_TEST_LAMBDA=1 -e AW_TEST_LAMBDA_IMAGE=agent-workspace/opencode)

# floci leaves a new group's first rule, open to everything, where AWS removes
# it when the file names others. aw must see that, and not start.
if said=$(docker exec "${settings[@]}" -e AW_UPSTREAM_API_KEY=none $name-server /aw/aw serve --sandbox lambda 2>&1); then echo "FAIL: aw started with an open network"; exit 1; fi
case "$said" in *"remove its other outbound rules"*) echo "ok   aw does not start while the network is open" ;; *) echo "FAIL: $said"; exit 1 ;; esac
group=$(on aws cloudformation describe-stack-resource --stack-name $stack --logical-resource-id SandboxGroup --query StackResourceDetail.PhysicalResourceId --output text)
on aws ec2 revoke-security-group-egress --group-id "$group" --ip-permissions 'IpProtocol=-1,IpRanges=[{CidrIp=0.0.0.0/0}]' >/dev/null

docker exec "${settings[@]}" -w /tmp $name-server /aw/sandbox.test -test.run 'TestProvidersConform/lambda' -test.v -test.timeout 100s | grep -v '^==='
docker exec "${settings[@]}" $name-server /aw/rehearse /aw/aw
