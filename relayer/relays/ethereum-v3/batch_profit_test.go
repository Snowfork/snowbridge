package executionV3

import (
	"context"
	"math/big"
	"testing"

	"github.com/snowfork/snowbridge/relayer/relays/gasestimator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func v2(nonce uint64, reward, delivery int64) batchCall {
	return batchCall{
		name: "EthereumInboundQueueV2.submit",
		v2: &v2Economics{
			nonce:    nonce,
			reward:   big.NewInt(reward),
			delivery: big.NewInt(delivery),
		},
	}
}

func v2Forced(nonce uint64, reward, delivery int64) batchCall {
	c := v2(nonce, reward, delivery)
	c.v2.pastMaxDelay = true
	return c
}

func v1(nonce uint64, pastMaxDelay bool) batchCall {
	return batchCall{
		name: "EthereumInboundQueue.submit",
		v1: &v1Economics{
			nonce:        nonce,
			pastMaxDelay: pastMaxDelay,
		},
	}
}

func TestV2BatchCoversCost(t *testing.T) {
	beacon := batchCall{name: "EthereumBeaconClient.submit"}

	t.Run("no v2 does not cover", func(t *testing.T) {
		assert.False(t, v2BatchCoversCost([]batchCall{beacon, v1(1, false)}, big.NewInt(100)))
	})

	t.Run("sum of rewards must exceed one batch fee plus deliveries", func(t *testing.T) {
		// rewards 80+30 = 110; fee 50 + deliveries 40+20 = 110; equal is not enough
		calls := []batchCall{beacon, v2(1, 80, 40), v2(2, 30, 20)}
		assert.False(t, v2BatchCoversCost(calls, big.NewInt(50)))
		calls[2].v2.reward = big.NewInt(31)
		assert.True(t, v2BatchCoversCost(calls, big.NewInt(50)))
	})

	t.Run("beacon and v1 fee is counted once inside the batch fee", func(t *testing.T) {
		// One message's reward covers the shared extrinsic, not a per-message copy of it.
		calls := []batchCall{beacon, v1(1, false), v2(7, 10, 4)}
		assert.True(t, v2BatchCoversCost(calls, big.NewInt(5)))
		assert.False(t, v2BatchCoversCost(calls, big.NewInt(6)))
	})
}

func TestFilterV1Piggybacks(t *testing.T) {
	beacon := batchCall{name: "EthereumBeaconClient.submit"}

	t.Run("drops V1 when V2 does not pay and not past max delay", func(t *testing.T) {
		calls := []batchCall{beacon, v1(9, false)}
		kept := filterV1Piggybacks(calls, false)
		require.Len(t, kept, 1)
		assert.Equal(t, "EthereumBeaconClient.submit", kept[0].name)
	})

	t.Run("keeps V1 past max delay without paying V2", func(t *testing.T) {
		calls := []batchCall{beacon, v1(9, true)}
		kept := filterV1Piggybacks(calls, false)
		require.Len(t, kept, 2)
		assert.Equal(t, uint64(9), kept[1].v1.nonce)
	})

	t.Run("keeps V1 when V2 pays even before max delay", func(t *testing.T) {
		calls := []batchCall{beacon, v2(1, 100, 10), v1(9, false)}
		kept := filterV1Piggybacks(calls, true)
		require.Len(t, kept, 3)
		assert.Equal(t, "EthereumInboundQueue.submit", kept[2].name)
	})
}

func TestFailedBatchIndexes(t *testing.T) {
	items := []gasestimator.BatchItemDryRun{
		{Index: 0, Success: true},
		{Index: 2, Success: false},
	}
	// Index 1 was not reported, so it is dropped with the explicit failure.
	assert.Equal(t, []int{1, 2}, failedBatchIndexes(3, items))
	assert.Empty(t, failedBatchIndexes(2, []gasestimator.BatchItemDryRun{
		{Index: 0, Success: true},
		{Index: 1, Success: true},
	}))
}

func TestSelectProfitableBatchKeepsPastMaxDelayWhenUnprofitable(t *testing.T) {
	// Mirrors the drop path in selectProfitableBatch when v2BatchCoversCost fails,
	// then filterV1Piggybacks (v2Pays=false) drops fresh V1 but keeps past-delay V1.
	calls := []batchCall{
		{name: "EthereumBeaconClient.submit"},
		v2(1, 1, 10),
		v2Forced(2, 1, 10),
		v1(3, false),
		v1(4, true),
	}
	fee := big.NewInt(100)
	require.False(t, v2BatchCoversCost(calls, fee))

	var kept []batchCall
	forced := 0
	for _, c := range calls {
		if c.v2 == nil {
			kept = append(kept, c)
			continue
		}
		if c.v2.pastMaxDelay {
			kept = append(kept, c)
			forced++
		}
	}
	require.Equal(t, 1, forced)
	kept = filterV1Piggybacks(kept, false)
	require.Len(t, kept, 3)
	assert.Equal(t, "EthereumBeaconClient.submit", kept[0].name)
	assert.Equal(t, uint64(2), kept[1].v2.nonce)
	assert.Equal(t, uint64(4), kept[2].v1.nonce)
}

func TestWithoutIndexesKeepsBeaconWhenV2Fails(t *testing.T) {
	calls := []batchCall{
		{name: "EthereumBeaconClient.submit"},
		v2(9, 1, 1),
		v1(1, false),
	}
	kept := withoutIndexes(calls, []int{1})
	require.Len(t, kept, 2)
	assert.Equal(t, "EthereumBeaconClient.submit", kept[0].name)
	assert.Equal(t, "EthereumInboundQueue.submit", kept[1].name)
	assert.True(t, batchHasMessage(kept))
	assert.False(t, batchHasMessage(kept[:1]))
}

func TestMustSplitBeaconFromV1Only(t *testing.T) {
	beacon := batchCall{name: "EthereumBeaconClient.submit"}

	assert.True(t, mustSplitBeaconFromV1Only([]batchCall{beacon, v1(1, true)}))
	assert.False(t, mustSplitBeaconFromV1Only([]batchCall{beacon, v2(1, 10, 1), v1(1, false)}))
	assert.False(t, mustSplitBeaconFromV1Only([]batchCall{v1(1, true)}))
	assert.False(t, mustSplitBeaconFromV1Only([]batchCall{beacon}))

	b, rest := peelBeacon([]batchCall{beacon, v1(9, true)})
	require.NotNil(t, b)
	require.Len(t, rest, 1)
	assert.Equal(t, "EthereumInboundQueue.submit", rest[0].name)
	assert.False(t, batchHasV2(rest))
	assert.True(t, batchHasV1(rest))
}

func TestSelectProfitableBatchSkipsDryRunForFreshV1Only(t *testing.T) {
	// writer is nil so invoking dryRunBatch would panic.
	r := &Relay{gasEstimator: gasestimator.New(gasestimator.Config{Enabled: true})}
	kept, err := r.selectProfitableBatch(context.Background(), []batchCall{v1(7, false)})
	require.NoError(t, err)
	assert.Empty(t, kept)
}
