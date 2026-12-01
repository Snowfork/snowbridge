package parachainV3

import (
	"math/big"
	"testing"

	"github.com/snowfork/go-substrate-rpc-client/v4/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func topicFor(n uint64) types.H256 {
	return types.H256{0xAA, byte(n >> 8), byte(n)}
}

func encodeMessages(t *testing.T, nonces ...uint64) []byte {
	t.Helper()
	msgs := make([]OutboundQueueMessage, 0, len(nonces))
	for _, n := range nonces {
		msgs = append(msgs, OutboundQueueMessage{
			Origin: types.H256{byte(n)},
			Nonce:  types.U64(n),
			Topic:  topicFor(n),
			Commands: []CommandWrapper{
				{Kind: 1, MaxDispatchGas: 100_000, Params: types.Bytes{byte(n), 0x01}},
			},
		})
	}
	raw, err := types.EncodeToBytes(msgs)
	require.NoError(t, err)
	return raw
}

// Mainnet 2026-11-22: BridgeHub block 9004875 committed nonces 1959 and 1960.
// Each order must resolve to its own message and its own leaf index.
func TestFindOrderMessageMultiMessageBlock(t *testing.T) {
	raw := encodeMessages(t, 1959, 1960)

	idx, m, err := findOrderMessage(raw, 1959)
	require.NoError(t, err)
	assert.Equal(t, uint64(0), idx)
	assert.Equal(t, types.U64(1959), m.Nonce)
	assert.Equal(t, topicFor(1959), m.Topic)

	idx, m, err = findOrderMessage(raw, 1960)
	require.NoError(t, err)
	assert.Equal(t, uint64(1), idx)
	assert.Equal(t, types.U64(1960), m.Nonce)
	assert.Equal(t, topicFor(1960), m.Topic)
}

func TestFindOrderMessageDecodesPastSiblings(t *testing.T) {
	// The match is last, so every earlier entry must be decoded to reach it.
	raw := encodeMessages(t, 10, 11, 12, 13)
	idx, m, err := findOrderMessage(raw, 13)
	require.NoError(t, err)
	assert.Equal(t, uint64(3), idx)
	assert.Equal(t, types.U64(13), m.Nonce)
	require.Len(t, m.Commands, 1)
	assert.Equal(t, types.Bytes{13, 0x01}, m.Commands[0].Params)
}

func TestFindOrderMessageErrors(t *testing.T) {
	_, _, err := findOrderMessage(encodeMessages(t, 1959, 1960), 1961)
	assert.ErrorContains(t, err, "found 0")

	_, _, err = findOrderMessage(encodeMessages(t, 7, 7), 7)
	assert.ErrorContains(t, err, "found 2")

	_, _, err = findOrderMessage(encodeMessages(t), 1)
	assert.ErrorContains(t, err, "found 0")

	_, _, err = findOrderMessage([]byte{0x08, 0x01}, 1) // claims 2 entries, truncated
	assert.ErrorContains(t, err, "decode message 0")
}

func v2Task(header uint32, nonces ...uint64) *Task {
	proofs := make([]MessageProof, 0, len(nonces))
	for _, n := range nonces {
		proofs = append(proofs, MessageProof{Message: OutboundQueueMessageWithFee{
			OriginalMessage: OutboundQueueMessage{Nonce: types.U64(n)},
			Fee:             *big.NewInt(int64(n)),
		}})
	}
	return &Task{Header: &types.Header{Number: types.BlockNumber(header)}, MessageProofs: &proofs}
}

func batchNonces(tasks []*Task) []uint64 {
	var out []uint64
	for _, task := range tasks {
		if task == nil || task.MessageProofs == nil {
			continue
		}
		for _, p := range *task.MessageProofs {
			out = append(out, uint64(p.Message.OriginalMessage.Nonce))
		}
	}
	return out
}

// Replays the shape of the mainnet 2026-11-22 bundle that reverted with
// InvalidNonce(): two tasks for block 9004875, each carrying 1959 and 1960.
func TestDedupeV2ProofsMainnetBundle(t *testing.T) {
	original := v2Task(9004875, 1960, 1959)
	tasks := []*Task{
		original,
		v2Task(9004876, 1963),
		v2Task(9004877, 1962),
		v2Task(9004875, 1960, 1959),
		v2Task(9004878, 1961),
		v2Task(9004879, 1964),
		v2Task(9004880, 1965),
	}

	out := dedupeV2Proofs(tasks)
	assert.Equal(t, []uint64{1960, 1959, 1963, 1962, 1961, 1964, 1965}, batchNonces(out))
	assert.Same(t, original, out[0], "untouched task is passed through")
	assert.Empty(t, *out[3].MessageProofs)
	assert.Len(t, *tasks[3].MessageProofs, 2, "input task is not mutated")
}

func TestDedupeV2ProofsKeepsV1AndNil(t *testing.T) {
	v1 := &Task{V1MessageProofs: &[]V1MessageProof{{}}}
	out := dedupeV2Proofs([]*Task{nil, v1, v2Task(1, 5), v2Task(2, 5, 6)})
	require.Len(t, out, 4)
	assert.Nil(t, out[0])
	assert.Same(t, v1, out[1])
	assert.Equal(t, []uint64{5, 6}, batchNonces(out))
	// The surviving copy keeps its own fee.
	assert.Equal(t, int64(6), (*out[3].MessageProofs)[0].Message.Fee.Int64())
}
