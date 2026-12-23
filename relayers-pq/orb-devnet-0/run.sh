#!/usr/bin/env bash
# Starts the local PQ Orbit devnet. Everything is pinned to leanVM 0.24.
# eth2-val-tools:master moved to leanVM 0.25 on 2026-12-21, which swaps the XMSS public
# key to P || root; the orb-devnet-0 clients can't load those keys. v0.1.1 is the last 0.24 build.
# Usage: run.sh [config name]   default orb-devnet-0; small-core has orbit members and core changes.
set -euo pipefail
name="${1:-orb-devnet-0}"
here="$(cd "$(dirname "$0")" && pwd)"
out="${PQ_OUT:-$(cd "$here/.." && pwd)/out}"; mkdir -p "$out"; pkg="$(cd "$out" && pwd)/ethereum-package"  # Kurtosis cannot upload a path containing ..
commit=c1cf02026a6f4b97e3fbb17096e2b699cf307526
[ -d "$pkg" ] || git clone -q -b pq-orb https://github.com/ethpandaops/ethereum-package.git "$pkg"
[ "$(git -C "$pkg" rev-parse HEAD)" = "$commit" ] || git -C "$pkg" checkout -q "$commit"
star="$pkg/src/prelaunch_data_generator/validator_keystores/validator_keystore_generator.star"
sed -i 's#eth2-val-tools:master"#eth2-val-tools:v0.1.1-9886d06@sha256:8a14f58d4b3d299e1d0c9ae9480c52a3b15983120c086c5baa71430231e6727b"#' "$star"
sed -i 's#ethereum-genesis-generator:pq-orb"#ethereum-genesis-generator:pq-orb@sha256:bf6fcd45b84a8f64af222363b72116de7437323b01075a16e2b64a95e0fb484a"#' "$pkg/src/package_io/constants.star"
grep -q 'eth2-val-tools:v0.1.1-9886d06@' "$star"
exec kurtosis run --image-download missing --enclave "$name" "$pkg" --args-file "$here/$name.yaml"
