#!/usr/bin/env bash
# Saves the votes of mainnet blocks for `participation.rs`: a random sample of epochs, and any given range.
# Usage: fetch_votes.sh <beacon api> <out dir> <random epochs> <from epoch> <to epoch> [bad-period first epoch] [last epoch]
set -euo pipefail
api="$1"; out="$2"; mkdir -p "$out"
export api out
one(){ s=$1; f="$out/$s.json"; [ -s "$f" ] && return 0
  for try in 1 2 3 4 5; do
    code=$(curl -s --compressed -m 60 -o "$f.raw" -w '%{http_code}' "$api/eth/v2/beacon/blocks/$s" || true)
    if [ "$code" = 404 ]; then echo '{"missing":true}' > "$f"; rm -f "$f.raw"; return 0; fi
    if [ "$code" = 200 ] && jq -c '.data.message | {slot, parent_root, prev_randao: .body.execution_payload.prev_randao, attestations: [.body.attestations[] | {data, committee_bits, aggregation_bits}]}' "$f.raw" > "$f.tmp"; then mv "$f.tmp" "$f"; rm -f "$f.raw"; return 0; fi
    sleep $((try * 3))
  done
  echo "slot $s: gave up, last status $code" >&2; rm -f "$f.raw" "$f.tmp"; }
export -f one
{ [ "$3" = 0 ] || python3 -I -c "import random,sys; r=random.Random(8558); print(*sorted(r.sample(range($4,$5),$3)),sep='\n')"; [ $# -lt 7 ] || seq "$6" "$7"; } > "$out/epochs"
# Each epoch, the block after its last votes, and the start of the epoch before it, whose prev_randao seeds the shuffle.
while read -r e; do seq $(((e - 1) * 32)) $(((e - 1) * 32 + 3)); seq $((e * 32)) $((e * 32 + 36)); done < "$out/epochs" | sort -nu | xargs -P 6 -I{} bash -c 'one {}'
echo "$(ls "$out" | grep -c json) slots, $(wc -l < "$out/epochs") epochs, $(grep -l missing "$out"/*.json | wc -l) without a block"; du -sh "$out"
