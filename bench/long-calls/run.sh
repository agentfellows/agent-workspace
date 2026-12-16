#!/bin/sh
# Runs each named harness's session against the slow tool, at once.
cd "$(dirname "$0")"
for h in "$@"; do
  (AW_HOME=$PWD/home AW_UPSTREAM_API_KEY=stand-in ./aw run -f "$h.yaml" --upstream http://127.0.0.1:18996 \
     --prompt "Call the slow tool once." > "$h.out" 2> "$h.err"; echo "$h exit $? $(date +%T)" >> exits.log) &
  sleep 2
done
wait
