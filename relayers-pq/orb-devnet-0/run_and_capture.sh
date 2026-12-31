#!/usr/bin/env bash
# Starts a devnet, waits for finality (up to 25 minutes: Lodestar's validators, which hold about half
# the stake, take minutes to load), then saves and checks test vectors.
# Stop other devnets first. Usage: run_and_capture.sh [config name] [epochs to capture, default 4]
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"; name="${1:-orb-devnet-0}"; epochs="${2:-4}"; out="${PQ_OUT:-$(cd "$here/.." && pwd)/out}/$name"; mkdir -p "$out"
"$here/run.sh" "$name" > "$out/run.log" 2>&1 || { tail -5 "$out/run.log"; exit 1; }
: > "$out/apis"
for c in cl-1:4000 cl-2:4000 cl-3:3500 cl-4:4000; do
  n=$(docker ps --format '{{.Names}}' | grep "^${c%:*}-"); echo "${c%:*} $(docker port "$n" "${c#*:}/tcp" | head -1)" >> "$out/apis"
done
api=$(awk '$1=="cl-2"{print $2}' "$out/apis"); f=0
for _ in $(seq 150); do
  f=$(curl -sm5 "http://$api/eth/v1/beacon/states/head/finality_checkpoints" | jq -r .data.finalized.epoch || echo 0)
  [ "${f:-0}" -ge 1 ] && break; sleep 10
done
[ "${f:-0}" -ge 1 ] || { echo "no finality after 25 minutes"; exit 1; }
el=$(docker port "$(docker ps --format '{{.Names}}' | grep '^el-2-')" 8545/tcp | head -1)
"$here/capture.sh" "$api" "$out/vectors" "$epochs" "$el"
python3 -I "$here/check_vectors.py" "$(ls -td "$out"/vectors/epoch-* | head -1)"
