#!/bin/bash
# Round 2: the trial on AWS. It costs money from `up` until `down`: about
# 4 cents an hour, and about 13 more for each sandbox while it runs.
#
#   ./aws.sh before              list what the account holds already
#   ./aws.sh up [domain]         make everything; the domain is for the DNS check
#   ./aws.sh dns on|off          AWS's own DNS in the network (off is the design)
#   ./aws.sh check [name]...     run checks on the server (those of `must` when none is named)
#   ./aws.sh outside             try to reach the server from here
#   ./aws.sh down                remove it all, and compare the account with `before`
#
# TRIAL_QUIET, TRIAL_MANY, TRIAL_DURATION, TRIAL_MAX_SECONDS, TRIAL_UPSTREAM and
# TRIAL_MODEL are passed on. A real model's key is never passed: the owner
# writes AW_UPSTREAM_API_KEY=... in /etc/aw-trial/key on the server.
set -euo pipefail
cd "$(dirname "$0")"
export AWS_PROFILE=aw-trial AWS_REGION=us-east-1 AWS_PAGER=
unset AWS_ENDPOINT_URL
stack=aw-trial
mkdir -p out

# Only as the trial's own user, never as root or in another account's profile.
who=$(aws sts get-caller-identity --query Arn --output text)
case "$who" in *:user/aw-trial) ;; *) echo "logged in as ${who##*:}, not user/aw-trial" >&2; exit 1 ;; esac
account=$(aws sts get-caller-identity --query Account --output text)
images=arn:aws:lambda:$AWS_REGION:$account:microvm-image:
image=$images${TRIAL_IMAGE_NAME:-$stack} # which one the checks use

output() { aws cloudformation describe-stacks --stack-name $stack --query "Stacks[0].Outputs[?OutputKey=='$1'].OutputValue" --output text; }

settle() { # wait until the stack is $1
  local s
  while s=$(aws cloudformation describe-stacks --stack-name $stack --query 'Stacks[0].StackStatus' --output text) && [ "$s" != "$1" ]; do
    case "$s" in *FAILED | *ROLLBACK*)
      aws cloudformation describe-stack-events --stack-name $stack --output text \
        --query "StackEvents[?contains(ResourceStatus,'FAILED')].[LogicalResourceId,ResourceStatusReason]" | head >&2
      echo "the stack is $s; ./aws.sh down removes it" >&2; exit 1 ;; esac
    sleep 5
  done
}

inventory() { # what this region, and the account, hold: one name a line
  q() { local what=$1; shift; aws "$@" --output text | tr '\t' '\n' | sed "/^None$/d;/^$/d;s/^/$what /"; }
  {
    q vpc ec2 describe-vpcs --query 'Vpcs[].VpcId'
    q subnet ec2 describe-subnets --query 'Subnets[].SubnetId'
    q group ec2 describe-security-groups --query 'SecurityGroups[].GroupId'
    q interface ec2 describe-network-interfaces --query 'NetworkInterfaces[].NetworkInterfaceId'
    q instance ec2 describe-instances --query "Reservations[].Instances[?State.Name!='terminated'].InstanceId[]"
    q volume ec2 describe-volumes --query 'Volumes[].VolumeId'
    q snapshot ec2 describe-snapshots --owner-ids self --query 'Snapshots[].SnapshotId'
    q address ec2 describe-addresses --query 'Addresses[].AllocationId'
    q gateway ec2 describe-internet-gateways --query 'InternetGateways[].InternetGatewayId'
    q dhcp ec2 describe-dhcp-options --query 'DhcpOptions[].DhcpOptionsId'
    q endpoint ec2 describe-vpc-endpoints --query 'VpcEndpoints[].VpcEndpointId'
    q stack cloudformation describe-stacks --query 'Stacks[].StackName'
    q logs logs describe-log-groups --query 'logGroups[].logGroupName'
    q logpolicy logs describe-resource-policies --query 'resourcePolicies[].policyName'
    q bucket s3api list-buckets --query 'Buckets[].Name'
    q role iam list-roles --query 'Roles[].RoleName'
    q profile iam list-instance-profiles --query 'InstanceProfiles[].InstanceProfileName'
    q zone route53 list-hosted-zones --query 'HostedZones[].Name'
    q image lambda-microvms list-microvm-images --query 'items[].name'
    q connector lambda-core list-network-connectors --query 'NetworkConnectors[].Name'
    machines | sed 's/^/machine /'
  } | sort
}

machines() { aws lambda-microvms list-microvms --output text --query "items[?starts_with(imageArn,'$images$stack') && state!='TERMINATED'].microvmId" | tr '\t' '\n' | sed '/^None$/d;/^$/d'; }

parameters() { # $1: the domain, $2: AWS's DNS, true or false
  echo "ParameterKey=Domain,ParameterValue=$1 ParameterKey=DnsSupport,ParameterValue=$2"
}

build() { # $1: the image's name, then more options; waits until it is made
  local s bucket; bucket=$(output Bucket)
  aws lambda-microvms create-microvm-image --name "$1" --code-artifact "uri=s3://$bucket/${code:-image.zip}" \
    --base-image-arn "arn:aws:lambda:$AWS_REGION:aws:microvm-image:al2023-1" --build-role-arn "$(output BuildRole)" \
    --cpu-configurations architecture=ARM_64 --resources minimumMemoryInMiB=2048 --tags aw-trial=1 \
    --logging "{\"cloudWatch\":{\"logGroup\":\"/aws/lambda-microvms/$stack\"}}" "${@:2}" \
    --hooks '{"port":9000,"microvmImageHooks":{"ready":"ENABLED","readyTimeoutInSeconds":120},"microvmHooks":{"run":"ENABLED","runTimeoutInSeconds":10}}' >/dev/null
  while s=$(aws lambda-microvms get-microvm-image --image-identifier "$images$1" --query state --output text) && [ "$s" != CREATED ]; do
    case "$s" in *FAILED) aws logs tail "/aws/lambda-microvms/$stack" --since 1h | tail -30 >&2; echo "the image is $s" >&2; exit 1 ;; esac
    sleep 5
  done
}

up() {
  [ -s out/before.txt ] || { echo "run ./aws.sh before first" >&2; exit 1; }
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o image/trial .
  (cd image && rm -f ../out/image.zip && zip -q ../out/image.zip Dockerfile trial)
  # shellcheck disable=SC2046
  aws cloudformation create-stack --stack-name $stack --template-body file://stack.yaml --capabilities CAPABILITY_IAM \
    --tags Key=aw-trial,Value=1 --parameters $(parameters "${1:-}" false) >/dev/null
  settle CREATE_COMPLETE
  local bucket; bucket=$(output Bucket)
  aws s3 cp --quiet out/image.zip "s3://$bucket/image.zip"
  aws s3 cp --quiet image/trial "s3://$bucket/trial"
  build "$stack"
  on_server 600 "until [ -e /var/lib/aw-trial-ready ]; do sleep 2; done; /snap/bin/aws --version"
  if [ -n "${1:-}" ]; then
    echo "Where $1's parent is managed, add an NS record for $1 to each of:"
    output NameServers | tr ' ' '\n'
  fi
}

on_server() { # $1: seconds it may take, $2: a shell script; prints what it printed
  local server id s
  server=$(output Server)
  until [ "$(aws ssm describe-instance-information --filters "Key=InstanceIds,Values=$server" --query 'length(InstanceInformationList)' --output text)" = 1 ]; do sleep 3; done
  id=$(aws ssm send-command --instance-ids "$server" --document-name AWS-RunShellScript --query Command.CommandId --output text \
    --parameters "$(python3 -c 'import json,sys; print(json.dumps({"commands":[sys.argv[1]],"executionTimeout":[sys.argv[2]]}))' "$2" "$1")")
  while sleep 2; s=$(aws ssm get-command-invocation --command-id "$id" --instance-id "$server" --query Status --output text 2>/dev/null || echo Pending); do
    case "$s" in Pending | InProgress | Delayed) ;; *) break ;; esac
  done
  aws ssm get-command-invocation --command-id "$id" --instance-id "$server" --query '[StandardOutputContent,StandardErrorContent]' --output text
  [ "$s" = Success ]
}

trial() { # $1: seconds it may take, then what to run
  local limit=$1 pass="" v; shift
  for v in TRIAL_QUIET TRIAL_MANY TRIAL_DURATION TRIAL_MAX_SECONDS TRIAL_UPSTREAM TRIAL_MODEL TRIAL_HIDE; do [ -z "${!v:-}" ] || pass+=" $v='${!v}'"; done
  on_server "$limit" "set -e
export PATH=\$PATH:/snap/bin HOME=/root AWS_REGION=$AWS_REGION
aws s3 cp --quiet s3://$(output Bucket)/trial /usr/local/bin/trial && chmod 755 /usr/local/bin/trial
if [ -r /etc/aw-trial/key ]; then set -a; . /etc/aw-trial/key; set +a; fi
export TRIAL_IMAGE=$image TRIAL_CONNECTOR=$(output Connector) TRIAL_SERVER_IP=10.42.1.10 TRIAL_PRIVATE_HOST=$(output PrivateHost)
export TRIAL_PUBLIC=$(output ServerPublic) TRIAL_CANARY=$(aws cloudformation describe-stacks --stack-name $stack --query "Stacks[0].Parameters[?ParameterKey=='Domain'].ParameterValue" --output text)
export TRIAL_CANARY_LOG=/aws/route53/$stack TRIAL_CANARY_WAIT=90 $pass
$*"
}

down() {
  local id bucket
  for id in $(machines); do aws lambda-microvms terminate-microvm --microvm-identifier "$id" >/dev/null; done
  while [ -n "$(machines)" ]; do sleep 3; done
  for id in "$stack" "$stack-caps"; do
    if aws lambda-microvms get-microvm-image --image-identifier "$images$id" >/dev/null 2>&1; then
      aws lambda-microvms delete-microvm-image --image-identifier "$images$id" >/dev/null
      while aws lambda-microvms get-microvm-image --image-identifier "$images$id" >/dev/null 2>&1; do sleep 3; done
    fi
  done
  if aws cloudformation describe-stacks --stack-name $stack >/dev/null 2>&1; then
    bucket=$(aws cloudformation describe-stack-resources --stack-name $stack --logical-resource-id Files --query 'StackResources[0].PhysicalResourceId' --output text)
    case "$bucket" in $stack-files-*) aws s3 rm --quiet --recursive "s3://$bucket" ;; esac
    aws cloudformation delete-stack --stack-name $stack
    while s=$(aws cloudformation describe-stacks --stack-name $stack --query 'Stacks[0].StackStatus' --output text 2>/dev/null); do
      [ "$s" != DELETE_FAILED ] || { echo "the stack was not all removed" >&2; exit 1; }
      sleep 5
    done
  fi
  # AWS makes this role by itself with the first connector, and refuses to
  # delete it while anything uses it.
  id=AWSServiceRoleForLambda
  if ! grep -q "^role $id\$" out/before.txt && aws iam get-role --role-name $id >/dev/null 2>&1; then
    aws iam delete-service-linked-role --role-name $id >/dev/null
    for _ in $(seq 30); do aws iam get-role --role-name $id >/dev/null 2>&1 || break; sleep 2; done
  fi
  inventory > out/after.txt
  if diff out/before.txt out/after.txt; then echo "the account holds what it held before"; else echo "^ not as before" >&2; exit 1; fi
}

case "${1:-}" in
  before) inventory > out/before.txt; echo "$(wc -l < out/before.txt | tr -d ' ') things noted in out/before.txt" ;;
  up) up "${2:-}" ;;
  dns) domain=$(aws cloudformation describe-stacks --stack-name $stack --query "Stacks[0].Parameters[?ParameterKey=='Domain'].ParameterValue" --output text)
    case "${2:-}" in on) v=true ;; off) v=false ;; *) echo "on or off?" >&2; exit 2 ;; esac
    # shellcheck disable=SC2046
    aws cloudformation update-stack --stack-name $stack --use-previous-template --capabilities CAPABILITY_IAM --parameters $(parameters "$domain" $v) >/dev/null
    settle UPDATE_COMPLETE ;;
  check) shift; [ $# -gt 0 ] || set -- must
    trial "${TRIAL_LIMIT:-3000}" trial check "$@" | sed "s/$account/<account>/g" | tee "out/$(date +%H%M%S)-$1.txt" ;;
  caps) # a second image, in which root may set firewall rules: TRIAL_IMAGE_NAME=aw-trial-caps TRIAL_HIDE=1 ./aws.sh check
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o image/trial .
    (cd image && rm -f ../out/caps.zip && zip -q ../out/caps.zip Dockerfile trial)
    aws s3 cp --quiet out/caps.zip "s3://$(output Bucket)/caps.zip"
    aws s3 cp --quiet image/trial "s3://$(output Bucket)/trial"
    code=caps.zip build "$stack-caps" --additional-os-capabilities ALL ;;
  outside) trial 300 "nohup trial hold 120 > /tmp/hold 2>&1 & for i in \$(seq 90); do [ -s /tmp/hold ] && break; sleep 1; done; cat /tmp/hold" > out/hold.json
    go run . outside "$(grep -m1 '^{' out/hold.json)" ;;
  down) down ;;
  *) sed -n '2,15p' "$0"; exit 2 ;;
esac
