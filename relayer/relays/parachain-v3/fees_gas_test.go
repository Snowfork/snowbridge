package parachainV3

import "testing"

func TestValidateProfitabilityConfigFeeGasVsMaxTxGas(t *testing.T) {
	origFee := BaseBeefyFiatShamirFeeGas
	t.Cleanup(func() { BaseBeefyFiatShamirFeeGas = origFee })

	// The Glamsterdam default prices BEEFY calldata, so it exceeds the execution floor.
	if BaseBeefyFiatShamirFeeGas <= BaseBeefyFiatShamirGas {
		t.Fatalf("default fee gas %d expected above execution floor %d", BaseBeefyFiatShamirFeeGas, BaseBeefyFiatShamirGas)
	}
	if err := validateProfitabilityConfig(); err != nil {
		t.Fatalf("defaults: unexpected error: %v", err)
	}

	BaseBeefyFiatShamirFeeGas = MaxTxGas + 1
	if err := validateProfitabilityConfig(); err == nil {
		t.Fatal("fee gas above MaxTxGas: expected error")
	}
}

func TestCalldataGasFloor(t *testing.T) {
	// Measured on an Amsterdam-rules mainnet fork: a 59,780-byte submitFiatShamir batch used
	// 3,840,920 = 15,000 + 64*59,780. The relayer's 21,000 base is 6,000 more conservative.
	if got, want := calldataGasFloor(59_780), uint64(3_846_920); got != want {
		t.Fatalf("calldataGasFloor(59780)=%d, want %d", got, want)
	}
	if got := calldataGasFloor(0); got != 21_000 {
		t.Fatalf("calldataGasFloor(0)=%d, want 21000", got)
	}
}
