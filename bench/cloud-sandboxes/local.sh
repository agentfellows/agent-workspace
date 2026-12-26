#!/bin/bash
# Round 1: the trial on one machine, with floci and Docker in AWS's place. It
# tests these scripts, not AWS. Needs Docker and Go.
#
#   ./local.sh up              start it
#   ./local.sh check [name]... run checks (all but "long" when none is named)
#   ./local.sh outside         try to reach the server from another network
#   ./local.sh open-dns        make the network leak lookups, as AWS's does by default
#   ./local.sh shut-dns        close that again
#   ./local.sh open            give machines the whole internet, as AWS does by default
#   ./local.sh down            remove all of it
set -euo pipefail
cd "$(dirname "$0")"
net=aw-trial-private; server=10.213.7.10; self=10.213.7.20; stack=aw-trial
arch=$(docker version --format '{{.Server.Arch}}')
label=(--label aw-trial=1)

in_server() { docker exec "${extra[@]}" aw-trial-server "$@"; }
extra=(-e "AWS_ENDPOINT_URL=http://$self:4566")

standin() { # $1: open, for a network that lets lookups out
  docker rm -f aw-trial-standin >/dev/null 2>&1 || true
  docker run -d --name aw-trial-standin "${label[@]}" --network $net --ip $self -v /var/run/docker.sock:/var/run/docker.sock \
    -v "$PWD/image/trial:/trial:ro" -e STANDIN_FLOCI=http://aw-trial-floci:4566 -e STANDIN_NETWORK=$net -e STANDIN_IMAGE=aw-trial/machine \
    -e STANDIN_SERVER_IP=$server -e STANDIN_IP=$self -e STANDIN_DNS="${1:-}" docker:29-cli /trial standin >/dev/null
}

up() {
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags='-s -w' -o image/trial .
  docker build -q -t aw-trial/machine image & 
  docker pull -q amazon/aws-cli:2.44.8 & docker pull -q docker:29-cli & docker pull -q floci/floci:2.7.0 & wait
  docker network create "${label[@]}" --subnet 10.213.7.0/24 $net >/dev/null
  docker network create "${label[@]}" aw-trial-public >/dev/null
  docker run -d --name aw-trial-floci "${label[@]}" --network $net floci/floci:2.7.0 >/dev/null
  standin
  docker run -d --name aw-trial-server "${label[@]}" --network $net --ip $server -v "$PWD/image/trial:/usr/local/bin/trial:ro" \
    -v "$PWD/stack.yaml:/stack.yaml:ro" -e AWS_ACCESS_KEY_ID=test -e AWS_SECRET_ACCESS_KEY=test -e AWS_REGION=us-east-1 -e AWS_PAGER= \
    --entrypoint sleep amazon/aws-cli:2.44.8 infinity >/dev/null
  docker network connect aw-trial-public aw-trial-server
  for _ in $(seq 60); do in_server aws sts get-caller-identity >/dev/null 2>&1 && break; sleep 1; done
  # The same file AWS will be given.
  in_server aws cloudformation create-stack --stack-name $stack --template-body file:///stack.yaml --capabilities CAPABILITY_IAM \
    --parameters ParameterKey=Domain,ParameterValue=canary.test >/dev/null
  until [ "$(in_server aws cloudformation describe-stacks --stack-name $stack --query 'Stacks[0].StackStatus' --output text)" = CREATE_COMPLETE ]; do sleep 1; done
  in_server aws cloudformation describe-stacks --stack-name $stack --query 'Stacks[0].Outputs' --output table
  in_server aws lambda-microvms create-microvm-image --name aw-trial --code-artifact uri=s3://"$(output Bucket)"/image.zip \
    --base-image-arn arn:aws:lambda:us-east-1:aws:microvm-image:al2023-1 --build-role-arn "$(output BuildRole)" --query imageArn --output text
}

output() { in_server aws cloudformation describe-stacks --stack-name $stack --query "Stacks[0].Outputs[?OutputKey=='$1'].OutputValue" --output text; }

settings() {
  local connector image
  connector=${CONNECTOR:-$(output Connector)}
  image=$(in_server aws lambda-microvms list-microvm-images --query 'items[0].imageArn' --output text)
  extra+=(-e TRIAL_IMAGE="$image" -e TRIAL_CONNECTOR="$connector" -e "TRIAL_SERVER_IP=$server" -e TRIAL_PLAIN=1
    -e "TRIAL_CANARY_SERVER=$self" -e "TRIAL_CANARY_URL=http://$self:4566" -e "TRIAL_DNS_SERVER=$self")
  for v in TRIAL_QUIET TRIAL_MANY; do [ -z "${!v:-}" ] || extra+=(-e "$v=${!v}"); done
}

case "${1:-}" in
  up) up ;;
  check) shift; settings; [ $# -gt 0 ] || set -- network dns private neighbours token hosts model files lost many clean
    in_server trial check "$@" ;;
  outside) settings
    public=$(docker inspect -f '{{(index .NetworkSettings.Networks "aw-trial-public").IPAddress}}' aw-trial-server)
    out=$(mktemp); docker exec "${extra[@]}" -e TRIAL_PUBLIC="$public" aw-trial-server trial hold 25 > "$out" & 
    until [ -s "$out" ]; do sleep 1; done
    # On the public network, as the internet is; also on the private one, but for the machine's address only.
    docker run --rm "${label[@]}" --network aw-trial-public --network $net -v "$PWD/image/trial:/trial:ro" --entrypoint /trial aw-trial/machine outside "$(cat "$out")"
    wait; rm "$out" ;;
  open-dns) standin open ;;
  shut-dns) standin ;;
  open) CONNECTOR=arn:aws:lambda:us-east-1:aws:network-connector:aws-network-connector:INTERNET_EGRESS; settings
    in_server trial check network ;;
  down) docker ps -aq --filter label=aw-trial=1 | xargs -r docker rm -f >/dev/null
    docker network ls -q --filter label=aw-trial=1 | xargs -r docker network rm >/dev/null; echo "nothing left" ;;
  *) sed -n '2,13p' "$0"; exit 2 ;;
esac
