# relayers-pq

Prototype of a Snowbridge light client for post-quantum Ethereum (PQ Orbit, [EIP-8558](https://eips.ethereum.org/EIPS/eip-8558)), its relayer and its tests. Not for production.

The BridgeHub pallet that uses `pq-proofs/light-client` is in [polkadot-sdk, branch `snowbridge-pq-light-client`](https://github.com/alistair-singh/polkadot-sdk/pull/7).

| Folder | What it holds |
|---|---|
| `pq-proofs/light-client` | The verification rules (`no_std`), shared with the pallet |
| `pq-proofs/tool` | Builds the proofs and updates; tampering and reorg tests; mainnet vote check (`participation`) |
| `pq-proofs/relayer` | The relayer; `local.sh` runs it with a local BridgeHub, `public.sh` follows the public orb-devnet-0 instead; `outage.sh` takes validators offline |
| `pq-proofs/fixtures` | Updates from a real devnet, used by the tests here and in the pallet |
| `pq-proofs/bench`, `pq-proofs/wasm` | Timing of a whole update, native and in WebAssembly |
| `xmss-verify` | leanXMSS signature checks for one slot, and their timing |
| `orb-devnet-0` | Starts a local PQ Orbit devnet and saves test data from it |
| `mainnet-core` | What the core would look like with today's mainnet validators |

## Tests

```sh
cd relayers-pq/pq-proofs && cargo test --release
```

## Run it locally

Needs Docker, Kurtosis, `jq`, Rust, and a checkout of the polkadot-sdk branch above. Output goes to `relayers-pq/out`, or to `PQ_OUT`.

```sh
export PQ_OUT=$PWD/relayers-pq/out
(cd relayers-pq/pq-proofs && CARGO_TARGET_DIR=$PQ_OUT/pq-proofs-target cargo build --release)
(cd <polkadot-sdk> && SKIP_WESTEND_RUNTIME_WASM_BUILD=1 SKIP_ROCOCO_RUNTIME_WASM_BUILD=1 SKIP_PALLET_REVIVE_FIXTURES=1 \
  CARGO_TARGET_DIR=$PQ_OUT/sdk-target cargo build --locked --release -p polkadot-omni-node -p staging-chain-spec-builder -p bridge-hub-westend-runtime)
relayers-pq/orb-devnet-0/run.sh small-core      # then wait for finality, about 20 minutes
relayers-pq/pq-proofs/relayer/local.sh          # logs and submitted.jsonl in $PQ_OUT/relayer
```

To use the public orb-devnet-0, with its 7,168-member core, no local devnet is needed. Build the vote check with `cargo build --release -p pq-proofs --example slots`, in the same target folder.

```sh
relayers-pq/pq-proofs/relayer/public.sh         # logs in $PQ_OUT/public
relayers-pq/pq-proofs/relayer/public.sh slots   # share of stake that voted, slot by slot
```

The mainnet-sized benchmark and runtime test need a mainnet beacon state (Fulu, SSZ):

```sh
cargo run --release -p pq-proofs -- mainnet <state.ssz> <out folder>      # in relayers-pq/pq-proofs
```

Then set `PQ_MAINNET_DIR` to that folder (absolute path) when building the pallet with `runtime-benchmarks`, or when running the ignored runtime test.
