package parachainV3

// Relayer-side gas for fee estimation (not on-chain enforcement). Tune when gateway/beefy costs shift.
// Limit floor uses MaxDispatchGas; fee pricing uses BaseUnlockGas/BaseMintGas — see contracts/src/Gateway.sol.
import (
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/snowfork/snowbridge/relayer/prices"
)

const (
	relayBlockTimeSecs = 6 // nominal relay block time for RELAY_SKIP_MAX_LAG_SECS → blocks
)

var (
	// Conservative BEEFY execution floor for aggregate3 gas limit; OOG on nested v2_submit beats
	// losing a race. Calldata cost is covered separately: the limit is always raised to the
	// calldata floor (calldataGasFloor) before sending.
	BaseBeefyFiatShamirGas = getEnvUint64("BASE_BEEFY_FIAT_SHAMIR_GAS", 2_000_000)
	// Expected BEEFY burn for static fast-path profitability only. Under Glamsterdam a
	// submitFiatShamir batch is priced at its calldata floor (EIP-7976, 64 gas per byte): the
	// proof is 55.5-56.6 KB, about 3.64M gas, measured by replaying a week of mainnet batches on
	// an Amsterdam-rules fork (execution alone is ~1.09M).
	BaseBeefyFiatShamirFeeGas = getEnvUint64("BASE_BEEFY_FIAT_SHAMIR_FEE_GAS", 3_800_000)
	BaseBeefyTwoPhaseGas      = getEnvUint64("BASE_BEEFY_TWO_PHASE_GAS", 1_000_000)
	// Message gas below is priced for Glamsterdam (EIP-8037, EIP-8038), measured on an
	// Amsterdam-rules mainnet fork and rounded up about 15%.
	// v2_submit without its commands: measured 137_356, or 200_854 for the first nonce in a
	// 256-nonce bitmap bucket.
	BaseMessageVerificationGas = getEnvUint64("BASE_MESSAGE_VERIFICATION_GAS", 160_000)
	// ERC20 unlock to a recipient holding none of the token: measured 146_518 to 165_433.
	BaseUnlockGas = getEnvUint64("BASE_UNLOCK_GAS", 200_000)
	// Ether unlock to a new account: measured 212_874.
	BaseUnlockEtherGas = getEnvUint64("BASE_UNLOCK_ETHER_GAS", 250_000)
	// Foreign token mint to a new holder: measured 141_796.
	BaseMintGas              = getEnvUint64("BASE_MINT_GAS", 170_000)
	BaseV1StaticRewardWei    = getEnvUint64("BASE_V1_STATIC_REWARD_WEI", 250_000_000_000_000) // 0.00025 ETH
	BaseV1StaticGas          = getEnvUint64("BASE_V1_STATIC_GAS", 150_000)
	HighGasPriceThresholdWei = getEnvUint64("HIGH_GAS_PRICE_THRESHOLD_WEI", 250_000_000) // 0.25 gwei
	// Handover skip window must exceed PROFITABILITY_MAX_DELAY_SECS (checked in validateProfitabilityConfig).
	RelaySkipMaxLagSecs   = getEnvUint64("RELAY_SKIP_MAX_LAG_SECS", 28800) // 8 hours
	RelaySkipMaxLagBlocks = RelaySkipMaxLagSecs / relayBlockTimeSecs

	// Optional fork eth_call before V2 fast-path broadcast; default uses static gas × live base fee.
	FastPathDryRun = getEnvBool("FAST_PATH_DRY_RUN", false)
	// Inflates profitability cost for a full EIP-1559 base-fee uptick between submit and inclusion.
	FastPathBaseFeeMarginBps    = getEnvUint64("FAST_PATH_BASE_FEE_MARGIN_BPS", 1250)
	FastPathCatchUpIntervalSecs = getEnvUint64("FAST_PATH_CATCHUP_INTERVAL_SECS", 120)
)

// Called at relay startup (not init) so bad env returns an error instead of import-time panic.
func validateProfitabilityConfig() error {
	if maxDelaySecs := prices.MaxDelaySecs(); RelaySkipMaxLagSecs <= maxDelaySecs {
		return fmt.Errorf("RELAY_SKIP_MAX_LAG_SECS (%d) must be greater than PROFITABILITY_MAX_DELAY_SECS (%d)",
			RelaySkipMaxLagSecs, maxDelaySecs)
	}
	// The fee gas includes BEEFY calldata, which the gas limit covers through the calldata floor
	// rather than BASE_BEEFY_FIAT_SHAMIR_GAS, so it is only bounded by the per-tx cap.
	if BaseBeefyFiatShamirFeeGas > MaxTxGas {
		return fmt.Errorf("BASE_BEEFY_FIAT_SHAMIR_FEE_GAS (%d) must be ≤ MAX_TX_GAS (%d)",
			BaseBeefyFiatShamirFeeGas, MaxTxGas)
	}
	return nil
}

func getEnvUint64(key string, defaultVal uint64) uint64 {
	valStr := os.Getenv(key)
	if valStr == "" {
		return defaultVal
	}
	val, err := strconv.ParseUint(valStr, 10, 64)
	if err != nil {
		log.Printf("Invalid value for %s: %v, using default %d", key, err, defaultVal)
		return defaultVal
	}
	return val
}

func getEnvBool(key string, defaultVal bool) bool {
	valStr := os.Getenv(key)
	if valStr == "" {
		return defaultVal
	}
	val, err := strconv.ParseBool(valStr)
	if err != nil {
		log.Printf("Invalid value for %s: %v, using default %v", key, err, defaultVal)
		return defaultVal
	}
	return val
}

// V2 fast-path fee gas: BaseBeefyFiatShamirFeeGas plus messages (not the higher limit floor or multicall headroom).
func staticAggregate3FeeGas(minSubmitProofGasSum uint64) uint64 {
	return BaseBeefyFiatShamirFeeGas + multicall3AggregateOverheadBuffer + minSubmitProofGasSum
}

// Multicall3 gas heuristics; gatewayDispatchOverheadBuffer must match DISPATCH_OVERHEAD_GAS_V2 in contracts/src/Gateway.sol.
var (
	gatewayDispatchOverheadBuffer     = getEnvUint64("GATEWAY_DISPATCH_OVERHEAD_BUFFER", 24_000)
	multicall3AggregateOverheadBuffer = getEnvUint64("MULTICALL3_AGGREGATE_OVERHEAD_BUFFER", 120_000)
	// Headroom so sequential BEEFY + v2_submit still passes Gateway gasleft()*63/64; fast path uses AllowFailure=false.
	multicallBeefyGasHeadroom = getEnvUint64("MULTICALL_BEEFY_GAS_HEADROOM", 1_500_000)
	multicallMaxGasLimit      = min(getEnvUint64("MULTICALL_MAX_GAS_LIMIT", MaxTxGas), MaxTxGas)
	// EIP-7825 per-transaction gas cap. A batch whose gas limit exceeds it can never be
	// included, so batches are filled only up to it.
	MaxTxGas = getEnvUint64("MAX_TX_GAS", 16_777_216)
)

// Most MinGasSum a batch can carry when the same transaction also updates BEEFY.
func beefyBatchMinGasBudget() uint64 {
	return saturatingSub(MaxTxGas, multicallGasFloor(0))
}

// Most MinGasSum a message-only (direct-relay) batch can carry.
func directRelayBatchMinGasBudget() uint64 {
	return saturatingSub(MaxTxGas, multicall3AggregateOverheadBuffer)
}

func saturatingSub(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

// Calldata floor of a transaction (EIP-7623, raised by EIP-7976 in Glamsterdam to 64 gas per byte,
// zero or not). A tx whose gas limit is below it can never be included. The 21,000 base is the
// pre-Glamsterdam intrinsic cost (Glamsterdam's is lower), so this is safe on both sides of the fork.
const (
	calldataFloorBaseGas    = 21_000
	calldataFloorGasPerByte = 64
)

func calldataGasFloor(calldataLen int) uint64 {
	return calldataFloorBaseGas + calldataFloorGasPerByte*uint64(calldataLen)
}
