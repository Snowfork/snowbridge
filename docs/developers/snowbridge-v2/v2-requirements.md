---
description: The exact runtime surface a parachain must expose for Snowbridge V2 token transfers and Transact.
---

# V2 Requirements

This is the complete list of what the Snowbridge V2 SDK (`@snowbridge/api`) calls on, sends to,
or expects from a non-Asset Hub parachain. It is derived from the V2 transfer code (`toEthereumSnowbridgeV2.ts`,
`toPolkadotSnowbridgeV2.ts`, `transfers/toEthereum/*FromParachain.ts`, `transfers/toPolkadot/*ToParachain.ts`)
and the registry builder's feature detection.

Requirements are grouped by what the chain wants to support. Most chains only need **token transfers**
(Sections 1–3). The optional token features (Section 4) and **Transact** (Section 5) add to that; they never
replace it. Each direction can also be enabled on its own (see [Enabling](#enabling)).

## Which sections apply

| I want to support… | Sections |
|---|---|
| Receiving Ether and ERC-20s from Ethereum | 1, 2 |
| Sending Ether and ERC-20s to Ethereum | 1, 3 |
| Bridging the chain's own token (a PNA) | 1–3, plus 4.1 |
| Users paying Snowbridge fees in the native token | 1–3, plus 4.2 |
| Ethereum accounts calling extrinsics on the chain | 1–3, plus 5.1 |
| Chain accounts calling contracts on Ethereum | 1–3, plus 5.2 |

The settings chains ask about most often:

| Chain setting | Token transfers | PNA / native-token fee | Transact on the parachain | Contract call on Ethereum |
|---|---|---|---|---|
| `polkadotXcm.execute` allowed for signed accounts | Parachain → Ethereum only | Parachain → Ethereum only | not needed | **required** |
| `query_delivery_fees` implemented | Parachain → Ethereum only | Parachain → Ethereum only | not needed | **required** |
| `AliasOrigin` weighed below `MAX` | Parachain → Ethereum only | Parachain → Ethereum only | **required** | **required** |
| Aliasing allowed on the chain (`Aliasers`) | not needed | not needed | **required** | not needed |
| Teleports with Asset Hub | not needed | **required** | not needed | not needed |
| Ether accepted as a fee asset | optional | optional | optional | optional |

Locations below are relative to the parachain unless stated otherwise.

| Name | Location |
|---|---|
| DOT | `{ parents: 1, interior: Here }` |
| Ether | `{ parents: 2, interior: X1(GlobalConsensus(Ethereum { chain_id })) }` |
| ERC-20 | `{ parents: 2, interior: X2(GlobalConsensus(Ethereum { chain_id }), AccountKey20 { network: None, key }) }` |
| Native token | `{ parents: 0, interior: Here }` |
| Asset Hub | `{ parents: 1, interior: X1(Parachain(1000)) }` |

## 1. Common to every feature

### Runtime APIs

| API | Method | Used for | Requirement |
|---|---|---|---|
| `XcmPaymentApi` | `query_xcm_weight` | Weighing every XCM the chain executes | Must weigh all XCM v5 instructions listed below. Must not return `Unimplemented` or a `MAX` weight. |
| `XcmPaymentApi` | `query_weight_to_asset_fee` | Converting weight to a fee | Must price **DOT**. Ether and the **native token** only if they are offered as fee assets (see [Fee assets](#fee-assets)). Queried with a `V4` asset ID, then retried with `V5`. |
| `DryRunApi` | `dry_run_call`, `dry_run_xcm` | Validation before signing | Strongly recommended. Without it, validation reports `DryRunNotSupportedOnDestination` and cannot confirm success. |
| `TransactionPaymentApi` | `query_info` | Source execution fee (`paymentInfo`) | Required for Parachain → Ethereum. |
| RPC | `system_accountNextIndex`, `system_properties`, `system_chain` | Nonce and chain properties | Standard. |

### XCM configuration

- **XCM v5 executor.** The negotiated XCM version with Asset Hub must be 5 in both directions (`polkadotXcm.supportedVersion`).
- **Asset Hub is the trusted reserve for DOT, Ether and every ERC-20** (`IsReserve`), with those assets held by the chain's sovereign account on Asset Hub.
- **Open HRMP channels with Asset Hub in both directions.**

### Fee assets

Ether is only strictly needed as a fee on Asset Hub and beyond: Bridge Hub takes the Ethereum execution fee (relayer reward) in Ether, and the user pays Ether on Ethereum for Ethereum → Polkadot. Asset Hub can buy or sell Ether in the same message with `ExchangeAsset` against its asset-conversion pools, so **the parachain does not have to accept Ether as a fee asset**:

| Direction | Default fee on the parachain | Without Ether fee support |
|---|---|---|
| Ethereum → parachain | Ether (`PayFees(Ether)`) | `feeAsset = DOT`: Asset Hub swaps Ether → DOT and the parachain is paid in DOT. Leftover Ether is deposited to the beneficiary on Asset Hub. |
| Parachain → Ethereum | DOT pays local and Asset Hub fees; Ether for Ethereum is withdrawn from the user | `feeTokenLocation = DOT`: Asset Hub swaps DOT → Ether. `feeTokenLocation = native`: see 4.2. |

Accepting Ether as a fee (`query_weight_to_asset_fee(weight, Ether)` succeeds, recorded as `hasEthBalance` in the registry) is a convenience, not a requirement. Swaps need:

- a DOT/Ether pool on Asset Hub with enough liquidity;
- the SDK to over-provision the input (the DOT → Ether swap is exact-out, `maximal: false`). Surplus is refunded on Asset Hub, not lost.

Sending Ether or WETH *as the token* still requires Ether to be registered on the chain (see Assets below); only its use as a fee is optional.

### Assets

- Ether and each bridged ERC-20 are registered in an asset pallet (`orml-tokens`, `pallet-assets` or similar) under **exactly** the locations above.
- An account that does not exist must be able to receive the bridged asset. Either the asset is sufficient, or the user must already hold the native token; otherwise validation reports `AccountDoesNotExist`.
- Existential deposits and minimum balances are read from the chain's own metadata.

## 2. Token transfers: Ethereum → parachain

The parachain only **receives** XCM from Asset Hub. It needs nothing beyond Section 1 and the points below.

### What arrives

Asset Hub executes the user's `InitiateTransfer { destination: parachain, preserve_origin: false }` and sends:

```
ReserveAssetDeposited([fee asset])   // Ether by default, or DOT if the user picks the DOT-fee option
PayFees(fee asset)
ReserveAssetDeposited([token])       // ERC-20 / Ether.  For a PNA native to this chain: ReceiveTeleportedAsset([token])
ClearOrigin
RefundSurplus
...custom XCM (optional; runs with no origin, see 5.1)
DepositAsset(AllOf(token), beneficiary)
DepositAsset(AllCounted(1), beneficiary)   // leftover fee asset
SetTopic(message id)
```

### Requirements

- **Barrier.** `AllowTopLevelPaidExecutionFrom` must allow Asset Hub. The leading `ReserveAssetDeposited` holds one asset, below the `MAX_ASSETS_FOR_BUY_EXECUTION` limit of 2, and is followed by `PayFees`.
- **Trader.** Must accept the fee asset in `PayFees`: Ether for the default option, DOT for the DOT-fee option. A chain that cannot price Ether is usable with the DOT-fee option only (see [Fee assets](#fee-assets)).
- **Reserves.** Asset Hub must be accepted as the reserve for Ether and ERC-20s.
- **Leftover fee deposit.** The leftover-fee `DepositAsset` must not trap funds. The SDK pads the fee so the leftover stays above the destination's Ether minimum balance. A minimum balance that is too high, or that differs from the registry, will trap the deposit.
- **Origin.** The origin is cleared before anything is deposited, so no aliasing happens on the chain.

### SDK calls against the parachain

`query_xcm_weight` and `query_weight_to_asset_fee` (Ether or DOT) on the destination XCM. `dry_run_xcm` with origin Asset Hub, on the message forwarded by Asset Hub's dry-run. `system.account` and the token balance of the beneficiary, for the account-existence and max-consumer checks.

## 3. Token transfers: Parachain → Ethereum

The parachain **executes** a user-signed XCM program and forwards it to Asset Hub with the user's origin preserved. This direction needs the most from the chain.

### Extrinsic

`polkadotXcm.execute(message: VersionedXcm (V5), max_weight)`, signed by the user.

- `ExecuteXcmOrigin` must map a signed origin to `AccountId32` or `AccountKey20`.
- **`XcmExecuteFilter` must allow the program below for ordinary signed accounts.** If it doesn't, the call fails with `polkadotXcm.Filtered` (pallet-xcm error index 2).
- `transferAssetsUsingTypeAndThen` **cannot** be used for V2. pallet-xcm always inserts `ClearOrigin` before the custom XCM on Asset Hub. Without an origin, Asset Hub forwards `ClearOrigin` instead of `AliasOrigin`, and Bridge Hub's V2 converter then rejects the message with `AliasOriginExpected`. Chains that only allow `transferAssetsUsingTypeAndThen` can still send to Ethereum over **V1** (see [Enabling](#enabling)).

### Program executed locally (default: DOT pays fees)

```
WithdrawAsset([DOT, Ether, token])   // token omitted when sending Ether
PayFees(DOT)                          // local execution + local delivery
SetAppendix([RefundSurplus, DepositAsset(AllCounted(3), user)])
InitiateTransfer {
  destination: Asset Hub,
  remote_fees: ReserveWithdraw(DOT),
  preserve_origin: true,              // → AliasOrigin(Parachain(id)/AccountId32(user)) on Asset Hub
  assets: [ReserveWithdraw(Ether), ReserveWithdraw(token)],   // PNA native to this chain: Teleport(token)
  remote_xcm: <Asset Hub program>,
}
SetTopic(message id)
```

With the DOT-fee option (`feeTokenLocation = DOT`), Ether is bought on Asset Hub with `ExchangeAsset`, so the chain never withdraws Ether.

### Requirements

- **Executor.** Must support `WithdrawAsset`, `PayFees`, `SetAppendix`, `RefundSurplus`, `DepositAsset`, `InitiateTransfer` with `preserve_origin: true`, and `SetTopic`.
- **`AliasOrigin` must be weighed below `MAX`.** The registry builder probes this with `query_xcm_weight([AliasOrigin(..)])` and sets `supportsAliasOrigin` from it. Only the weight is checked: the alias is executed on Asset Hub, not on the chain, so the chain's own `Aliasers` can stay empty.
- **Withdrawals.** Must be able to withdraw DOT, Ether and ERC-20s in the leading `WithdrawAsset`. Any custom barrier, filter or asset-transactor code that inspects that instruction must handle each of them without panicking.
- **Reserves.** DOT, Ether and ERC-20s are reserve-withdrawn to Asset Hub. No teleports are used.
- **`XcmPaymentApi.query_delivery_fees(Asset Hub, forwarded XCM)`** must be implemented:
  - The SDK calls it with two arguments (API v1) and falls back to three, with DOT as the asset (API v2).
  - It must return `Ok` with XCM V4 or V5 assets. `Unimplemented` or any other error aborts the quote.
  - The fee is read from the DOT entry (`{ parents: 1, Here }`), or the native entry when the native token is the fee asset. An empty list, or one without that asset, is treated as a fee of 0 with a warning. That is only correct if the chain really charges nothing for delivery to Asset Hub; otherwise local execution runs out of fees.
- **Account location.** The user's location on Asset Hub, `Parachain(id)/AccountId32` or `AccountKey20`, is a child of the chain's own location. Asset Hub's `AliasChildLocation` therefore accepts the alias without governance action. Bridge Hub derives the Ethereum agent from that same origin.
- **Funded accounts.** The user needs the token itself and the fee asset: DOT for Polkadot-side fees plus Ether for Ethereum execution and any service fee (default), or only DOT when Asset Hub swaps for the Ether. The chain's sovereign account on Asset Hub must hold matching DOT, Ether and ERC-20 reserves.

### SDK calls against the parachain

- `query_xcm_weight` on the local program. The result is padded by 25% and capped at the chain's max weight; this becomes `max_weight` for `execute`.
- `query_weight_to_asset_fee(DOT)`, or `(native)` for chains without DOT balances.
- `query_delivery_fees(Asset Hub, ..)`.
- `dry_run_call` with origin `Signed(user)`. It passes `result_xcms_version = 4` and retries without it. The result must include the XCM forwarded to Asset Hub, under a V4 or V5 location.
- Balance reads for native, DOT, Ether and the token.
- `paymentInfo` on the extrinsic.

## 4. Optional token features

These are the only features that need **teleports** between the chain and Asset Hub. A chain that bridges only Ether and ERC-20s, and takes fees in DOT or Ether, can leave teleports disabled.

### 4.1 Polkadot-native assets (PNAs)

For an asset whose reserve is this parachain:

1. Create it as a foreign asset on Asset Hub, with reserves configured so teleports between Asset Hub and the chain are trusted both ways (`TeleportableAssetWithTrustedReserve` on Asset Hub).
2. Register it on Bridge Hub (`EthereumSystem` / `EthereumSystemV2` `register_token`). The Ethereum token ID is `TokenIdOf` of `GlobalConsensus(Polkadot)/Parachain(id)/<local junctions>`. V1 and V2 exports derive it the same way.
3. The chain's asset registry must map `{ parents: 0, interior: <local junctions> }` to the asset, as the location the SDK uses on the chain. The SDK records three locations for each PNA in the registry:
   - `location`: local to the chain;
   - `locationOnAH`: `{ parents: 1, X(Parachain(id), ..) }`;
   - `locationOnEthereum`.
4. **Ethereum → parachain:** the token arrives as `ReceiveTeleportedAsset([token])`, so the chain must trust Asset Hub as a teleporter for it. Sending it as a reserve transfer fails on Asset Hub with `UntrustedReserveLocation`.
5. **Parachain → Ethereum:** the token is withdrawn in the leading `WithdrawAsset` and sent with `Teleport(token)`. The no-panic rule from Section 3 applies to the native asset in that instruction.

No Gateway approval is needed on Ethereum: the Gateway burns PNAs directly from the sender.

### 4.2 Native token as the fee asset

With `feeTokenLocation = native` (Parachain → Ethereum), the user pays every fee in the chain's native token:

- The native token is teleported to Asset Hub and swapped native → DOT → Ether there, so teleports must be enabled as in 4.1.
- Asset Hub needs a native/DOT pool with enough liquidity, as well as the DOT/Ether pool.
- `query_weight_to_asset_fee(native)` must succeed. `query_delivery_fees` is read in the native token, with the same empty-list rule as Section 3.

## 5. Transact

Transact needs everything in Sections 1–3 for its direction, plus the following. It is independent of the token features in Section 4.

### 5.1 Ethereum → Transact on the parachain

An Ethereum account dispatches a call on the parachain. For the call to run as that account, the message must reach the chain with the Ethereum origin `{ parents: 2, X2(GlobalConsensus(Ethereum { chain_id }), AccountKey20 { key }) }` aliased in by Asset Hub, instead of the cleared origin used for token transfers. The chain then needs:

- **Aliasing.** `Aliasers` must let Asset Hub alias Ethereum locations. Example: [People chain](https://github.com/polkadot-fellows/runtimes/blob/93d62ed/system-parachains/people/people-polkadot/src/xcm_config.rs#L229-L230).
- **Location to account.** `LocationToAccountId` must convert the Ethereum location into a local account, for example with `ExternalConsensusLocationsConverterFor` or `HashedDescription`.
- **`AliasOrigin` and `Transact`** must be weighable by `query_xcm_weight`, and the call itself must pass the chain's `SafeCallFilter`.

{% hint style="warning" %}
**SDK status.** For parachain destinations, the SDK's `customXcm` option currently forwards the message with `preserve_origin: false`, so custom instructions run **after** `ClearOrigin`, with no origin. A `Transact` that needs a signed origin will fail on the parachain. The SDK does not yet support origin-preserving Transact on parachains; Transact on Asset Hub works (see [Transact on AssetHub & Parachain](typescript-sdk/transact-ah.md)).
{% endhint %}

### 5.2 Parachain → contract call on Ethereum

A parachain account calls a contract on Ethereum, passed to the SDK as `contractCall`. The SDK appends `Transact { origin_kind: SovereignAccount, call }` to the program forwarded to Bridge Hub, and the Gateway executes the call from the account's **agent**.

- **No extra chain configuration** beyond Section 3. The account's origin is already preserved through Asset Hub, and Bridge Hub derives the agent from `Parachain(id)/AccountId32(account)`.
- **An agent must exist on Ethereum** for that origin. Create it with `v2_createAgent` on the Gateway or with the SDK's `createAgent()` (see [Create Agent](typescript-sdk/create-agent.md)).
- The Ethereum execution fee also covers the call's gas, so the user pays more Ether (or more DOT when Asset Hub swaps for it).

## 6. SDK and registry integration

These are changes on the Snowbridge side, but each chain needs them:

- **A `ParachainBase` implementation for the runtime's `specName`** (`web/packages/api/src/parachains/`), registered in `parachains/index.ts`. It implements:
  - `getAssets`, which discovers Ether, ERC-20s and PNAs and returns their locations, decimals and minimum balances;
  - `getLocationBalance`, including native-token balances when a PNA is the native token;
  - `getDotBalance` and `getXC20DOT`.
- **Registry environment** (`registry/scripts/buildRegistry.ts`):
  - an RPC endpoint under `parachains`;
  - the parachain ID in `v2_parachains` (both directions) **or** `v2_from_ethereum_parachains` (Ethereum → parachain on V2, parachain → Ethereum on V1);
  - route filters for any asset that should only travel to particular chains.
- **Feature gates computed by the registry builder** (`Parachain.features`):

  | Direction | Required features |
  |---|---|
  | Ethereum → parachain on V2 | `hasXcmPaymentApi`, `xcmVersion === "v5"`, and `supportsV2` or `supportsV2FromEthereum` |
  | Parachain → Ethereum on V2 | 1–3, plus `supportsAliasOrigin` |

  `hasDryRunApi` and `hasDotBalance` select validation behaviour and the fee path. `hasEthBalance` only records whether the chain accepts Ether as a fee; it does not gate V2.
- **dApp:** token and chain icons at `public/images/<symbol>.png` and `public/images/polkadot_<id>.png`. The dApp reads `features.supportsV2` to choose V2 fee options for parachain → Ethereum.

## Enabling

| Registry entry | Ethereum → parachain | Parachain → Ethereum |
|---|---|---|
| neither | V1 (no PNAs to parachains) | V1 via `transferAssetsUsingTypeAndThen` |
| `v2_from_ethereum_parachains` | V2 | V1 via `transferAssetsUsingTypeAndThen` |
| `v2_parachains` | V2 | V2 via `polkadotXcm.execute` |

Use `v2_from_ethereum_parachains` while a chain satisfies Sections 1–2 but not Section 3, for example while `execute` is filtered or `query_delivery_fees` is unimplemented.

## Verifying a chain

Every requirement above can be checked against a live chain without signing anything:

1. `polkadotXcm.supportedVersion` on the chain and on Asset Hub shows v5 for each other.
2. `query_xcm_weight` on single-instruction v5 programs (`AliasOrigin`, `PayFees`, `InitiateTransfer`, `SetHints`) returns finite weights.
3. `query_weight_to_asset_fee` succeeds for DOT, and for Ether and the native token if they are offered as fee assets.
4. `query_delivery_fees(Asset Hub, ..)` returns `Ok` with V4 or V5 assets: DOT, or an empty list if delivery is free.
5. `dry_run_call(Signed(user), polkadotXcm.execute(<program above>))` returns `Ok`, not `Filtered` and not a runtime panic, for each asset type the chain supports (Ether, ERC-20, native PNA).
6. Feed the forwarded XCM into `dry_run_xcm` on Asset Hub, with origin the parachain, and then on Bridge Hub, with origin Asset Hub. Bridge Hub must emit `ethereumOutboundQueueV2.MessageQueued` with the expected `UnlockNativeToken` or `MintForeignToken` command.
7. For Ethereum → parachain, the SDK's `validate()` dry-runs Asset Hub and the destination end to end.

## Common failure modes

| Symptom | Cause |
|---|---|
| `polkadotXcm.Filtered` from `execute` | `XcmExecuteFilter` does not allow user programs |
| Quote fails with "Can not query XCM Weight" on parachain → Ethereum | `query_delivery_fees` returns `Unimplemented` (the SDK reuses the weight error message) |
| `couldNotSwap` fee error | No Asset Hub pool, or not enough liquidity, for the DOT → Ether or native → DOT swap used by the DOT- or native-fee option |
| `UntrustedReserveLocation` on Asset Hub, Ethereum → parachain | A parachain-native PNA was sent as a reserve transfer; it must be teleported |
| `AliasOriginExpected` on Bridge Hub | The program reached Asset Hub without an origin (for example, sent via `transferAssetsUsingTypeAndThen`) |
| `BadOrigin` from `Transact` on the parachain | The message arrived with a cleared origin (see the SDK status note in 5.1), or the chain does not let Asset Hub alias Ethereum origins |
| Runtime panic (`wasm unreachable`) when the native asset is in the leading `WithdrawAsset` | Chain-specific barrier, filter or transactor code that cannot handle its native asset there; the chain must fix it |
| `Barrier` in `dry_run_xcm` on the source with more than 2 withdrawn assets | Artifact of `dry_run_xcm`, which has no weight credit; real `execute` passes `TakeWeightCredit`. Use `dry_run_call` |
