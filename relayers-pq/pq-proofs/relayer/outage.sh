#!/usr/bin/env bash
# Needs the small-core devnet (../../orb-devnet-0/run.sh small-core). Stops and restarts two of its containers.
# Usage: outage.sh [work folder]. Takes about 25 minutes. Takes devnet validators offline while the relayer runs. Stake: Lodestar 48%, Prysm 40%, Teku 9%, Lighthouse 3%.
here="$(cd "$(dirname "$0")" && pwd)"; W="${1:-${PQ_OUT:-$here/../../out}/relayer-faults}"
name(){ docker ps --format '{{.Names}}' | grep "^$1-"; }  # running ones only; an older devnet's stopped containers have similar names
prysm=$(name vc-3); teku=$(name cl-4)
api=http://$(docker port $(name cl-2) 4000/tcp | head -1)
say(){ echo "$(date -u +%T) $* | head $(curl -s $api/eth/v1/beacon/headers/head | jq -r .data.header.message.slot), finalized epoch $(curl -s $api/eth/v1/beacon/states/head/finality_checkpoints | jq -r .data.finalized.epoch), BridgeHub epoch $(tail -1 "$W/client/submitted.jsonl" 2>/dev/null | jq -c '[.epoch,.finalized_slot]')"; }
"$here/local.sh" "$W" & l=$!
sleep 150; say "all online"
docker stop "$prysm" >/dev/null; say "Prysm off, 60% left"; sleep 400; say "after 400 s"
docker stop "$teku" >/dev/null; say "Teku off too, 51% left, and one of the relayer's two beacon nodes gone"; sleep 300; say "after 300 s"
docker start "$prysm" "$teku" >/dev/null; say "both started again"; sleep 480; say "after 480 s"
kill $l; wait
