#!/usr/bin/env bash
# Like local.sh, but follows the public orb-devnet-0, with its 7,168-member core, instead of a local devnet.
# Usage: public.sh [work folder, default relayers-pq/out/public]. An existing folder is resumed.
# Then, for the share of stake that voted in each slot:
#   public.sh slots [work folder]
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"; out="${PQ_OUT:-$(cd "$here/../.." && pwd)/out}"; port="${PROXY_PORT:-5098}"; rpc="${RPC_PORT:-9956}"
bin="${SDK_TARGET:-$out/sdk-target}/release"; pq="${PQ_TARGET:-$out/pq-proofs-target}/release"; api="http://127.0.0.1:$port"
trap 'kill $(jobs -p) 2>/dev/null || true; wait 2>/dev/null || true' EXIT INT TERM
slots=; if [ "${1:-}" = slots ]; then slots=1; shift; fi
work="${1:-$out/public}"; mkdir -p "$work/blocks"
python3 -I "$here/public_proxy.py" "$port" > "$work/proxy.log" 2>&1 & sleep 1
if [ -n "$slots" ]; then
  first=$(ls "$work/client" | sed -n 's/^store-\([0-9]*\)\.scale$/\1/p' | sort -n | head -1); head=$(curl -s "$api/eth/v1/beacon/headers/head" | jq -r .data.header.message.slot)
  export api work; one(){ [ -s "$work/blocks/$1.json" ] || { curl -sf -m 50 -o "$work/blocks/$1.tmp" "$api/eth/v2/beacon/blocks/$1" && mv "$work/blocks/$1.tmp" "$work/blocks/$1.json" || rm -f "$work/blocks/$1.tmp"; }; }; export -f one
  seq $((first * 32)) "$head" | xargs -P 4 -I{} bash -c 'one {}'
  "$pq/examples/slots" "$work/client" "$work/blocks"; exit
fi
if [ ! -f "$work/chain.json" ]; then
  "$bin/chain-spec-builder" -c "$work/plain.json" create -t development --relay-chain westend-local --para-id 1002 \
    --runtime "$bin/wbuild/bridge-hub-westend-runtime/bridge_hub_westend_runtime.compact.compressed.wasm" named-preset development
  "$bin/chain-spec-builder" -c "$work/raw.json" convert-to-raw "$work/plain.json"
  "$pq/pq-relayer" checkpoint "$work/client" "$work/raw.json" "$work/chain.json" --beacon "$api"
fi
"$bin/polkadot-omni-node" --chain "$work/chain.json" --base-path "$work/node" --dev-block-time 6000 --alice --force-authoring \
  --node-key 0000000000000000000000000000000000000000000000000000000000000001 --listen-addr /ip4/127.0.0.1/tcp/0 \
  --rpc-port "$rpc" --no-prometheus --no-hardware-benchmarks >> "$work/node.log" 2>&1 &
"$pq/pq-relayer" run "$work/client" --node "ws://127.0.0.1:$rpc" --beacon "$api" >> "$work/relayer.log" 2>&1 &
echo "logs in $work"; wait -n
