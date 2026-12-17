package parachainV3

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/snowfork/go-substrate-rpc-client/v4/types"
)

// Gas ceilings BridgeHub assigns since polkadot-sdk #13122 (dispatch_gas.rs).
const (
	unlockCeiling   = 600_000
	registerCeiling = 8_500_000
)

func erc20UnlockParams() types.Bytes {
	params := make([]byte, 96)
	copy(params[12:32], common.HexToAddress("0xdac17f958d2ee523a2206206994597c13d831ec7").Bytes())
	return params
}

func v2Proof(commands ...CommandWrapper) *MessageProof {
	proof := &MessageProof{}
	proof.Message.OriginalMessage.Commands = commands
	return proof
}

func TestBeefyBatchStaysUnderTxGasCap(t *testing.T) {
	batch := NewMessageBatchBuilder(common.Address{}, false, beefyBatchMinGasBudget())
	unlock := v2Proof(CommandWrapper{Kind: 2, MaxDispatchGas: types.NewU64(unlockCeiling)})
	added := 0
	for i := 0; i < 100; i++ {
		if batch.AddCall([]byte{1}, minGasForV2SubmitProof(unlock), 0, big.NewInt(0)) {
			added++
		}
	}
	if added == 0 || added == 100 {
		t.Fatalf("added %d of 100 unlock messages, want a partial batch", added)
	}
	if floor := multicallGasFloor(batch.MinGasSum); floor > MaxTxGas {
		t.Fatalf("batch gas floor %d exceeds MaxTxGas %d", floor, MaxTxGas)
	}
	if len(batch.Calls) != added {
		t.Fatalf("batch has %d calls, want %d", len(batch.Calls), added)
	}
}

// V2 nonces are a bitmap, so a later V2 message may still be added after one is skipped.
func TestV2BatchSkipsMessageThatDoesNotFitButKeepsSmallerOnes(t *testing.T) {
	batch := NewMessageBatchBuilder(common.Address{}, false, beefyBatchMinGasBudget())
	register := v2Proof(CommandWrapper{Kind: 3, MaxDispatchGas: types.NewU64(registerCeiling)})
	unlock := v2Proof(CommandWrapper{Kind: 2, MaxDispatchGas: types.NewU64(unlockCeiling)})

	if !batch.AddCall([]byte{1}, minGasForV2SubmitProof(register), 0, big.NewInt(0)) {
		t.Fatal("a single RegisterForeignToken should fit in a BEEFY batch")
	}
	if batch.AddCall([]byte{2}, minGasForV2SubmitProof(register), 0, big.NewInt(0)) {
		t.Fatal("a second RegisterForeignToken should not fit")
	}
	if !batch.AddCall([]byte{3}, minGasForV2SubmitProof(unlock), 0, big.NewInt(0)) {
		t.Fatal("an unlock should still fit after the register")
	}
	if floor := multicallGasFloor(batch.MinGasSum); floor > MaxTxGas {
		t.Fatalf("batch gas floor %d exceeds MaxTxGas %d", floor, MaxTxGas)
	}
}

func TestDirectRelayBatchStaysUnderTxGasCap(t *testing.T) {
	batch := NewMessageBatchBuilder(common.Address{}, true, directRelayBatchMinGasBudget())
	unlock := v2Proof(CommandWrapper{Kind: 2, MaxDispatchGas: types.NewU64(unlockCeiling)})
	for i := 0; i < 100; i++ {
		batch.AddCall([]byte{1}, minGasForV2SubmitProof(unlock), 0, big.NewInt(0))
	}
	if total := multicall3AggregateOverheadBuffer + batch.MinGasSum; total > MaxTxGas {
		t.Fatalf("direct-relay gas %d exceeds MaxTxGas %d", total, MaxTxGas)
	}
}

func TestExpectedUnlockGasDistinguishesEther(t *testing.T) {
	ether := CommandWrapper{Kind: 2, Params: make([]byte, 96)}
	if got := expectedCommandDispatchGas(&ether); got != BaseUnlockEtherGas {
		t.Fatalf("Ether unlock priced at %d, want BaseUnlockEtherGas %d", got, BaseUnlockEtherGas)
	}
	erc20 := CommandWrapper{Kind: 2, Params: erc20UnlockParams()}
	if got := expectedCommandDispatchGas(&erc20); got != BaseUnlockGas {
		t.Fatalf("ERC20 unlock priced at %d, want BaseUnlockGas %d", got, BaseUnlockGas)
	}
	mint := CommandWrapper{Kind: 4}
	if got := expectedCommandDispatchGas(&mint); got != BaseMintGas {
		t.Fatalf("mint priced at %d, want BaseMintGas %d", got, BaseMintGas)
	}
}

// V1 nonces must arrive in order per channel: once a V1 message is left out, no later message on
// that channel may be added, even if it would fit. Other channels are unaffected.
func TestV1BatchBlocksChannelAfterSkip(t *testing.T) {
	batch := NewMessageBatchBuilder(common.Address{}, false, 1_000_000)
	channelA := [32]byte{0xa}
	channelB := [32]byte{0xb}

	if !batch.AddV1Call(channelA, []byte{1}, 400_000, 0, big.NewInt(0)) {
		t.Fatal("first message on channel A should fit")
	}
	if batch.AddV1Call(channelA, []byte{2}, 700_000, 0, big.NewInt(0)) {
		t.Fatal("large message on channel A should not fit")
	}
	if batch.AddV1Call(channelA, []byte{3}, 100_000, 0, big.NewInt(0)) {
		t.Fatal("a later nonce on channel A must not be added after an earlier one was skipped")
	}
	if !batch.AddV1Call(channelB, []byte{4}, 100_000, 0, big.NewInt(0)) {
		t.Fatal("channel B should be unaffected")
	}
	if len(batch.Calls) != 2 {
		t.Fatalf("batch has %d calls, want 2", len(batch.Calls))
	}
}

func TestTxGasLimitIsCappedAtMaxTxGas(t *testing.T) {
	opts := &bind.TransactOpts{GasLimit: MaxTxGas + 1_000_000} // e.g. a large configured sink gas-limit
	(&BeefyInstantSyncer{}).applyMulticallGasFloor(opts, 0)
	if opts.GasLimit != MaxTxGas {
		t.Fatalf("GasLimit=%d after floor, want MaxTxGas %d", opts.GasLimit, MaxTxGas)
	}
	opts.GasLimit = 1_000_000
	applyEffectiveGasLimit(opts, &DryRunMetrics{EffectiveGasLimit: MaxTxGas * 2})
	if opts.GasLimit != MaxTxGas {
		t.Fatalf("GasLimit=%d after dry-run bump, want MaxTxGas %d", opts.GasLimit, MaxTxGas)
	}
	if multicallMaxGasLimit > MaxTxGas {
		t.Fatalf("multicallMaxGasLimit %d exceeds MaxTxGas %d", multicallMaxGasLimit, MaxTxGas)
	}
}
