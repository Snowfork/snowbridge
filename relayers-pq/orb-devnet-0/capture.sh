#!/usr/bin/env bash
# Saves test vectors from a running devnet, starting at the finalised epoch and covering 4 epochs by default
# Follows the head, saving each slot soon after it arrives: clients drop states once they are finalised. For both vote rules (two-thirds and one-third of one slot) it saves:
#   blocks/   every block (core votes of each slot are in the blocks after it)
#   states/   the state after every block: attesting sets, RANDAO mixes, registry, finalised checkpoint
#   duties/   who was on duty per epoch, to test our committee shuffle against
#   el/       execution headers by block hash, RLP and JSON, to test message proofs (only if an execution RPC is given)
# Usage: capture.sh <beacon-api host:port> <output dir> [epochs] [execution rpc host:port]
set -euo pipefail
api="http://$1"; root="$2"; epochs="${3:-4}"; el="${4:-}"
get(){ curl -fsS -m 60 "$api$1"; }
ssz(){ curl -fsS -m 60 -H 'Accept: application/octet-stream' "$api$1"; }
spe=$(get /eth/v1/config/spec | jq -r .data.SLOTS_PER_EPOCH)
fin=$(get /eth/v1/beacon/states/head/finality_checkpoints)
epoch=$(jq -r .data.finalized.epoch <<<"$fin")
[ "$epoch" -gt 0 ] || { echo "nothing finalised yet" >&2; exit 1; }
head_slot(){ get /eth/v1/beacon/headers/head | jq -r .data.header.message.slot; }
first=$((epoch * spe)); last=$((first + epochs * spe - 1))
out="$root/epoch-$epoch"; mkdir -p "$out"/{blocks,states,duties,el}
echo "$fin" > "$out/finality_checkpoints.json"
get /eth/v1/config/spec > "$out/spec.json"; get /eth/v1/beacon/genesis > "$out/genesis.json"
for s in $(seq "$first" "$last"); do
  # One slot behind the head, so that a late block isn't taken for a missing one.
  for _ in $(seq 100); do [ "$(head_slot)" -gt "$s" ] && break; sleep 2; done
  if [ $((s % spe)) = $((spe - 1)) ]; then get "/eth/v1/beacon/states/$s/committees?epoch=$((s / spe))" > "$out/duties/$((s / spe)).json"; fi
  hdr=$(get "/eth/v1/beacon/headers/$s" 2>/dev/null) || { echo "slot $s: no block"; continue; }
  sr=$(jq -r .data.header.message.state_root <<<"$hdr"); echo "$hdr" > "$out/blocks/$s.header.json"
  get "/eth/v2/beacon/blocks/$s" > "$out/blocks/$s.json"; ssz "/eth/v2/beacon/blocks/$s" > "$out/blocks/$s.ssz"
  ssz "/eth/v2/debug/beacon/states/$sr" > "$out/states/$s.ssz"; get "/eth/v2/debug/beacon/states/$sr" > "$out/states/$s.json"
  [ -n "$el" ] || continue
  bh=$(jq -r .data.message.body.signed_execution_payload_bid.message.parent_block_hash "$out/blocks/$s.json")
  rpc(){ curl -fsS -m 20 -H 'content-type: application/json' -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"$1\",\"params\":[$2]}" "http://$el"; }
  { rpc debug_getRawHeader "\"$bh\"" > "$out/el/$bh.json" && rpc eth_getBlockByHash "\"$bh\",false" > "$out/el/$bh.block.json"; } || echo "slot $s: no execution header"
done
echo "$out: slots $first-$last, $(ls "$out"/blocks/*.ssz | wc -l) blocks, $(ls "$out"/states/*.ssz | wc -l) states"; du -sh "$out"
