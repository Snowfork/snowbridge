#!/usr/bin/env bash
# Runs a local BridgeHub Westend with the PQ client, and the relayer, against a running devnet
# (../../orb-devnet-0/run.sh small-core). Stops both when interrupted.
# Usage: local.sh [work folder, default relayers-pq/out/relayer]. An existing folder is resumed.
# ONLY=node or ONLY=relayer starts just that one.
# Needs pq-relayer, polkadot-omni-node, chain-spec-builder and the runtime; ../../README.md says how to build them.
# PQ_OUT changes the output folder. SDK_TARGET and PQ_TARGET are the two cargo target folders.
set -euo pipefail
out="${PQ_OUT:-$(cd "$(dirname "$0")/../.." && pwd)/out}"; work="${1:-$out/relayer}"
bin="${SDK_TARGET:-$out/sdk-target}/release"; relayer="${PQ_TARGET:-$out/pq-proofs-target}/release/pq-relayer"
wasm="$bin/wbuild/bridge-hub-westend-runtime/bridge_hub_westend_runtime.compact.compressed.wasm"
beacons=()
for c in cl-2:4000 cl-4:4000; do  # Lighthouse, then Teku
  n=$(docker ps --format '{{.Names}}' | grep "^${c%:*}-" | head -1) || { echo "no ${c%:*} container: is the devnet running?" >&2; exit 1; }
  beacons+=(--beacon "http://$(docker port "$n" "${c#*:}/tcp" | head -1)")
done
mkdir -p "$work"
if [ ! -f "$work/chain.json" ]; then
  "$bin/chain-spec-builder" -c "$work/plain.json" create -t development --relay-chain westend-local --para-id 1002 --runtime "$wasm" named-preset development
  "$bin/chain-spec-builder" -c "$work/raw.json" convert-to-raw "$work/plain.json"
  "$relayer" checkpoint "$work/client" "$work/raw.json" "$work/chain.json" "${beacons[@]}"
fi
trap 'kill $(jobs -p) 2>/dev/null || true; wait 2>/dev/null || true' EXIT INT TERM
# 6 s blocks, as on BridgeHub. No relay chain, so blocks are sealed locally.
if [ "${ONLY:-node}" = node ]; then "$bin/polkadot-omni-node" --chain "$work/chain.json" --base-path "$work/node" --dev-block-time 6000 --alice --force-authoring \
  --node-key 0000000000000000000000000000000000000000000000000000000000000001 --listen-addr /ip4/127.0.0.1/tcp/0 \
  --rpc-port "${RPC_PORT:-9944}" --no-prometheus --no-hardware-benchmarks >> "$work/node.log" 2>&1 & fi
if [ "${ONLY:-relayer}" = relayer ]; then "$relayer" run "$work/client" --node "ws://127.0.0.1:${RPC_PORT:-9944}" "${beacons[@]}" >> "$work/relayer.log" 2>&1 & fi
echo "logs in $work"
wait -n
