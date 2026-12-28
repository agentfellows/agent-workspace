#!/bin/bash
# What `aw serve --sandbox lambda` needs on AWS (RFC 0033): one server, the
# closed network of its sandboxes, and their images. See docs/aws-lambda.md.
# It costs money from `up` until `down`, sessions or none.
#
#   ./setup.sh up [--web]       make the server and the network; --web opens ports 80 and 443
#   ./setup.sh image <name>...  build images/<name> for the sandboxes, or build it again
#   ./setup.sh check            say whether the server and the images are ready
#   ./setup.sh shell            open a shell on the server
#   ./setup.sh down             remove all of it, the server's disk with every record included
#
# It uses your own AWS login. AW_STACK names the stack (default agent-workspace)
# and AWS_REGION the region. AW_IMAGE_MEMORY is a sandbox's memory in MB (2048).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
stack=${AW_STACK:-agent-workspace}
export AWS_PAGER=
case "$stack" in *[!a-zA-Z0-9-]* | "") echo "AW_STACK may hold letters, digits and -" >&2; exit 2 ;; esac

die() { echo "$*" >&2; exit 1; }
output() { aws cloudformation describe-stacks --stack-name "$stack" --query "Stacks[0].Outputs[?OutputKey=='$1'].OutputValue" --output text; }
region() { local r=${AWS_REGION:-$(aws configure get region || true)}; [ -n "$r" ] || die "set AWS_REGION"; echo "$r"; }
images_arn() { echo "arn:aws:lambda:$(region):$(aws sts get-caller-identity --query Account --output text):microvm-image:$stack"; }
lines() { tr '\t' '\n' | sed '/^None$/d;/^$/d'; }

settle() { # wait until the stack is $1
  local s
  while s=$(aws cloudformation describe-stacks --stack-name "$stack" --query 'Stacks[0].StackStatus' --output text) && [ "$s" != "$1" ]; do
    case "$s" in *FAILED | *ROLLBACK*)
      aws cloudformation describe-stack-events --stack-name "$stack" --output text \
        --query "StackEvents[?contains(ResourceStatus,'FAILED')].[LogicalResourceId,ResourceStatusReason]" | head >&2
      die "the stack is $s; ./setup.sh down removes it" ;; esac
    sleep 5
  done
}

# context writes in $2 what the image $1 is built from: its own Dockerfile,
# with aw-shim as the first process, as root. The agent is user 1000.
context() {
  local name=$1 to=$2
  [ -f "$root/images/$name/Dockerfile" ] || die "there is no images/$name/Dockerfile"
  mkdir -p "$to/shared"
  cp -R "$root/images/$name" "$to/$name"
  for p in aw-tool aw-shim; do
    (cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH="${GOARCH:-arm64}" go build -trimpath -ldflags='-s -w' -o "$to/shared/$p" "./cmd/$p")
  done
  # Docker's official images, from AWS's own copy of them.
  sed -E 's#^FROM ([a-z]+:[^ ]+)#FROM public.ecr.aws/docker/library/\1#' "$to/$name/Dockerfile" > "$to/Dockerfile"
  cat >> "$to/Dockerfile" <<'END'

USER root
CMD ["aw-shim", "serve", "--addr", ":8080", "--hooks", ":9000", "--agent", "1000"]
END
}

up() {
  local web=no
  [ "${1:-}" != --web ] || web=yes
  echo "making $stack in $(region) as $(aws sts get-caller-identity --query Arn --output text)"
  aws cloudformation create-stack --stack-name "$stack" --template-body "file://$here/stack.yaml" --capabilities CAPABILITY_IAM \
    --tags "Key=agent-workspace,Value=$stack" --parameters "ParameterKey=Web,ParameterValue=$web" >/dev/null
  settle CREATE_COMPLETE
  echo "made. Next: ./setup.sh image pi, or another in images/"
}

image() {
  local name=$1 dir key arn verb s
  case "$name" in *[!a-z0-9-]* | "") die "an image's name holds a-z, 0-9 and -" ;; esac
  dir=$(mktemp -d); key=$name-$(date +%s).zip; arn=$(images_arn)-$name
  context "$name" "$dir/context"
  (cd "$dir/context" && zip -qr "../$key" .)
  aws s3 cp --quiet "$dir/$key" "s3://$(output Bucket)/$key"
  rm -r "$dir"
  verb=(create-microvm-image --name "$stack-$name" --tags "agent-workspace=$stack")
  if aws lambda-microvms get-microvm-image --image-identifier "$arn" >/dev/null 2>&1; then
    verb=(update-microvm-image --image-identifier "$arn")
  fi
  # ALL: without it not even root may set the firewall rule that shuts the
  # machine's metadata address. The agent has no capability at all.
  aws lambda-microvms "${verb[@]}" --code-artifact "uri=s3://$(output Bucket)/$key" \
    --base-image-arn "arn:aws:lambda:$(region):aws:microvm-image:al2023-1" --build-role-arn "$(output BuildRole)" \
    --cpu-configurations architecture=ARM_64 --resources "minimumMemoryInMiB=${AW_IMAGE_MEMORY:-2048}" \
    --additional-os-capabilities ALL --logging "{\"cloudWatch\":{\"logGroup\":\"/aws/lambda-microvms/$stack\"}}" \
    --hooks '{"port":9000,"microvmImageHooks":{"ready":"ENABLED","readyTimeoutInSeconds":120},"microvmHooks":{"run":"ENABLED","runTimeoutInSeconds":10}}' >/dev/null
  echo "building $stack-$name, a few minutes"
  while :; do
    s=$(aws lambda-microvms get-microvm-image --image-identifier "$arn" --query state --output text)
    case "$s" in
      CREATED | UPDATED) break ;;
      *FAILED) aws logs tail "/aws/lambda-microvms/$stack" --since 1h | tail -30 >&2; die "the image is $s" ;;
    esac
    sleep 5
  done
  echo "ready: a session file asks for it with  image: agent-workspace/$name"
}

on_server() { # runs a script there and prints what it printed
  local server id s
  server=$(output Server)
  id=$(aws ssm send-command --instance-ids "$server" --document-name AWS-RunShellScript --parameters "commands=[\"$1\"]" --query Command.CommandId --output text) || return 1 # a new server is not known there for its first minute
  while sleep 2; s=$(aws ssm get-command-invocation --command-id "$id" --instance-id "$server" --query Status --output text 2>/dev/null || echo Pending); do
    case "$s" in Pending | InProgress | Delayed) ;; *) break ;; esac
  done
  aws ssm get-command-invocation --command-id "$id" --instance-id "$server" --query StandardOutputContent --output text
  [ "$s" = Success ]
}

check() {
  on_server "test -e /var/lib/agent-workspace-ready && echo the server is ready" || die "the server is not ready yet"
  aws lambda-microvms list-microvm-images --output text --query "items[?starts_with(name,'$stack-')].[name,state]"
}

machines() { aws lambda-microvms list-microvms --output text --query "items[?starts_with(imageArn,'$(images_arn)-') && state!='TERMINATED'].microvmId" | lines; }

down() {
  local id bucket s
  aws cloudformation describe-stacks --stack-name "$stack" >/dev/null || die "there is no stack $stack"
  echo "This removes the server $(output Server) with its disk, every session's record and workspace on it, and all images of $stack."
  read -r -p "Type $stack to go on: " s
  [ "$s" = "$stack" ] || die "nothing was removed"
  for id in $(machines); do aws lambda-microvms terminate-microvm --microvm-identifier "$id" >/dev/null; done
  while [ -n "$(machines)" ]; do sleep 3; done
  for id in $(aws lambda-microvms list-microvm-images --output text --query "items[?starts_with(name,'$stack-')].imageArn" | lines); do
    aws lambda-microvms delete-microvm-image --image-identifier "$id" >/dev/null
    while aws lambda-microvms get-microvm-image --image-identifier "$id" >/dev/null 2>&1; do sleep 3; done
  done
  bucket=$(output Bucket)
  [ -n "$bucket" ] && [ "$bucket" != None ] && aws s3 rm --quiet --recursive "s3://$bucket"
  aws cloudformation delete-stack --stack-name "$stack"
  while s=$(aws cloudformation describe-stacks --stack-name "$stack" --query 'Stacks[0].StackStatus' --output text 2>/dev/null); do
    [ "$s" != DELETE_FAILED ] || die "not all of the stack was removed: look at it in CloudFormation"
    sleep 5
  done
  echo "removed. AWS's own role AWSServiceRoleForLambda stays, since other things in the account may use it; it costs nothing."
}

case "${1:-}" in
  up) up "${2:-}" ;;
  image) shift; [ $# -gt 0 ] || die "which image? one of: $(cd "$root/images" && for d in */Dockerfile; do echo "${d%/*}"; done | grep -v '^edge$' | xargs)"
    for name; do image "$name"; done ;;
  context) context "$2" "$3" ;; # for test-local.sh
  check) check ;;
  shell) exec aws ssm start-session --target "$(output Server)" ;;
  down) down ;;
  *) sed -n '2,14p' "$0"; exit 2 ;;
esac
