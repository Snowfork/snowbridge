package executionV3

import (
	"context"
	"fmt"
	"math/big"

	log "github.com/sirupsen/logrus"
	"github.com/snowfork/snowbridge/relayer/relays/gasestimator"
)

// submitBatchCalls writes the gated call list. Never ForceBatch beacon+V1-only:
// bare EthereumBeaconClient.submit first (FreeHeadersInterval / sync-committee
// Pays::No), then V1 alone with no beacon consensus in that extrinsic.
func (r *Relay) submitBatchCalls(ctx context.Context, calls []batchCall) error {
	if len(calls) == 0 {
		return nil
	}
	if !batchHasMessage(calls) {
		beacon, _ := peelBeacon(calls)
		if beacon == nil {
			return nil
		}
		log.Info("[instant-eth] bare EthereumBeaconClient.submit")
		return r.writer.WriteToParachainAndWatch(ctx, "EthereumBeaconClient.submit", beacon.payload)
	}
	if mustSplitBeaconFromV1Only(calls) {
		beacon, rest := peelBeacon(calls)
		var v1Count int
		for _, c := range rest {
			if c.name == "EthereumInboundQueue.submit" {
				v1Count++
			}
		}
		log.WithField("v1", v1Count).Info("[instant-eth] bare LC then V1-only submit (no beacon in message extrinsic)")
		if err := r.writer.WriteToParachainAndWatch(ctx, "EthereumBeaconClient.submit", beacon.payload); err != nil {
			return err
		}
		extrinsics, payloads := callsToForceBatch(rest)
		return r.writer.ForceBatch(ctx, extrinsics, payloads)
	}
	extrinsics, payloads := callsToForceBatch(calls)
	var v1Left, v2Left int
	for _, c := range calls {
		switch c.name {
		case "EthereumInboundQueue.submit":
			v1Left++
		case "EthereumInboundQueueV2.submit":
			v2Left++
		}
	}
	log.WithFields(log.Fields{
		"v1":    v1Left,
		"v2":    v2Left,
		"calls": len(extrinsics),
	}).Info("[instant-eth] ForceBatch")
	return r.writer.ForceBatch(ctx, extrinsics, payloads)
}

const maxBatchDryRunPasses = 4

// batchCall is one inner call of the force_batch ethereum-v3 submits.
// v2 is set only for EthereumInboundQueueV2.submit; v1 for EthereumInboundQueue.submit.
type batchCall struct {
	name    string
	payload interface{}
	v2      *v2Economics
	v1      *v1Economics
}

// v2Economics is the per-message half of `estimate message`: reward and the
// Asset Hub delivery fee. pastMaxDelay means the E→P max-delay (4h default) has
// elapsed since the Ethereum event block, so the batch fee gate may keep this
// call even when the batch is unprofitable.
type v2Economics struct {
	nonce        uint64
	reward       *big.Int
	delivery     *big.Int
	pastMaxDelay bool
}

// v1Economics gates legacy V1: piggyback on a paying V2 ForceBatch, or after
// pastMaxDelay (E→P 4h default) submit V1 alone (never ForceBatch beacon+V1-only —
// that turns a free bare LC into a paid extrinsic).
type v1Economics struct {
	nonce        uint64
	pastMaxDelay bool
}

// selectProfitableBatch dry-runs the assembled force_batch (the real BH
// extrinsic ethereum-v3 submits, optionally including a beacon update), drops
// inner calls that fail, and keeps V2 calls only when their combined reward
// exceeds that one batch extrinsic fee plus their combined AH delivery fees.
// V2 calls past the E→P max-delay are kept even when the batch is unprofitable.
// V1 piggybacks when that V2 batch covers the fee; V1 past the same max-delay
// is kept for a separate no-beacon submit (see submitBatchCalls). This is
// the sole Bridge Hub cost/dry-run source of truth; estimate message does not
// quote a bare-submit fee.
//
// When gas estimation is disabled the static per-message floor already ran for
// V2; V1 still goes through filterV1Piggybacks (any V2 present ≈ covering).
func (r *Relay) selectProfitableBatch(ctx context.Context, calls []batchCall) ([]batchCall, error) {
	if len(calls) == 0 {
		return calls, nil
	}
	if !r.gasEstimator.Enabled() {
		// No fee quote: any V2 that survived the static floor is treated as covering;
		// V1 alone still waits for max delay.
		_, _, n := v2BatchTotals(calls)
		return filterV1Piggybacks(calls, n > 0), nil
	}

	priced := make([]batchCall, 0, len(calls))
	for _, c := range calls {
		if c.name == "EthereumInboundQueueV2.submit" && c.v2 == nil {
			log.Warn("[instant-eth] dropping V2 call with no gas quote")
			continue
		}
		priced = append(priced, c)
	}
	calls = priced
	if _, _, n := v2BatchTotals(calls); n == 0 {
		calls = filterV1Piggybacks(calls, false)
	}

	var fee *big.Int
	for pass := 0; pass < maxBatchDryRunPasses; pass++ {
		if len(calls) == 0 {
			return nil, nil
		}
		dry, err := r.dryRunBatch(ctx, calls)
		if err != nil {
			return nil, err
		}
		if len(dry.Items) == 0 && !dry.DryRunSuccess {
			return nil, fmt.Errorf("force_batch dry-run failed: %s", gasEstimateErr(dry.DryRunError))
		}
		failed := failedBatchIndexes(len(calls), dry.Items)
		if len(failed) == 0 {
			if !dry.DryRunSuccess {
				return nil, fmt.Errorf("force_batch dry-run failed: %s", gasEstimateErr(dry.DryRunError))
			}
			fee = new(big.Int).Set(&dry.ExtrinsicFeeInEther)
			break
		}
		for _, i := range failed {
			fields := log.Fields{
				"call":          calls[i].name,
				"index":         i,
				"dryRunError":   gasEstimateErr(dry.DryRunError),
				"dryRunSuccess": dry.DryRunSuccess,
			}
			if calls[i].v2 != nil {
				fields["nonce"] = calls[i].v2.nonce
			}
			if calls[i].v1 != nil {
				fields["nonce"] = calls[i].v1.nonce
			}
			if i < len(dry.Items) {
				fields["itemSuccess"] = dry.Items[i].Success
				fields["itemError"] = gasEstimateErr(dry.Items[i].Error)
			}
			log.WithFields(fields).Info("[instant-eth] dropping inner call that failed the batch dry-run")
		}
		calls = withoutIndexes(calls, failed)
		fee = nil
	}
	if fee == nil {
		return nil, fmt.Errorf("force_batch dry-run still failing after dropping inner calls")
	}

	reward, delivery, n := v2BatchTotals(calls)
	v2Pays := n > 0 && v2BatchCoversCost(calls, fee)
	if n > 0 && !v2Pays {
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
		fields := log.Fields{
			"rewardWei":   reward.String(),
			"deliveryWei": delivery.String(),
			"batchFeeWei": fee.String(),
			"v2Count":     n,
			"forcedV2":    forced,
		}
		if forced > 0 {
			log.WithFields(fields).Info("[instant-eth] V2 batch unprofitable; keeping messages past max delay")
		} else {
			log.WithFields(fields).Info("[instant-eth] V2 rewards do not cover the batch fee plus delivery fees; dropping V2 calls")
		}
		calls = kept
	} else if n > 0 {
		log.WithFields(log.Fields{
			"rewardWei":   reward.String(),
			"deliveryWei": delivery.String(),
			"batchFeeWei": fee.String(),
			"v2Count":     n,
		}).Info("[instant-eth] batch reward covers fee plus delivery fees")
	}
	return filterV1Piggybacks(calls, v2Pays), nil
}

// filterV1Piggybacks keeps EthereumInboundQueue.submit only when a V2 batch
// already covers the force_batch fee, or the V1 message is past max delay
// (solo V1 is submitted without beacon — see mustSplitBeaconFromV1Only).
func filterV1Piggybacks(calls []batchCall, v2Pays bool) []batchCall {
	out := make([]batchCall, 0, len(calls))
	for _, c := range calls {
		if c.name != "EthereumInboundQueue.submit" {
			out = append(out, c)
			continue
		}
		past := c.v1 != nil && c.v1.pastMaxDelay
		if v2Pays || past {
			out = append(out, c)
			continue
		}
		fields := log.Fields{"call": c.name}
		if c.v1 != nil {
			fields["nonce"] = c.v1.nonce
		}
		log.WithFields(fields).Info("[instant-eth] dropping V1 until a paying V2 batch or max delay")
	}
	return out
}

func (r *Relay) dryRunBatch(ctx context.Context, calls []batchCall) (*gasestimator.BatchDryRun, error) {
	hexCalls := make([]string, len(calls))
	for i, c := range calls {
		encoded, err := r.writer.EncodeRuntimeCall(c.name, c.payload)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", c.name, err)
		}
		hexCalls[i] = fmt.Sprintf("0x%x", encoded)
	}
	return r.gasEstimator.EstimateBatch(ctx, hexCalls, r.keypair.PublicKey())
}

func v2BatchTotals(calls []batchCall) (reward, delivery *big.Int, n int) {
	reward = new(big.Int)
	delivery = new(big.Int)
	for _, c := range calls {
		if c.v2 == nil {
			continue
		}
		n++
		if c.v2.reward != nil {
			reward.Add(reward, c.v2.reward)
		}
		if c.v2.delivery != nil {
			delivery.Add(delivery, c.v2.delivery)
		}
	}
	return reward, delivery, n
}

// v2BatchCoversCost is true when the sum of V2 rewards is strictly greater than
// one batch extrinsic fee plus those messages' Asset Hub delivery fees. Beacon
// and V1 contribute fee and no reward, so they are inside batchFee exactly once.
// No V2 calls means the batch does not "pay" — V1 must wait for max delay (or a
// later paying V2) rather than forcing a paid force_batch on its own.
func v2BatchCoversCost(calls []batchCall, batchFee *big.Int) bool {
	reward, delivery, n := v2BatchTotals(calls)
	if n == 0 {
		return false
	}
	cost := new(big.Int)
	if batchFee != nil {
		cost.Set(batchFee)
	}
	cost.Add(cost, delivery)
	return reward.Cmp(cost) > 0
}

func failedBatchIndexes(callCount int, items []gasestimator.BatchItemDryRun) []int {
	ok := make([]bool, callCount)
	seen := make([]bool, callCount)
	for _, it := range items {
		i := int(it.Index)
		if i < 0 || i >= callCount {
			continue
		}
		seen[i] = true
		ok[i] = it.Success
	}
	var failed []int
	for i := 0; i < callCount; i++ {
		if !seen[i] || !ok[i] {
			failed = append(failed, i)
		}
	}
	return failed
}

func withoutIndexes(calls []batchCall, drop []int) []batchCall {
	if len(drop) == 0 {
		return calls
	}
	skip := make(map[int]struct{}, len(drop))
	for _, i := range drop {
		skip[i] = struct{}{}
	}
	out := make([]batchCall, 0, len(calls))
	for i, c := range calls {
		if _, ok := skip[i]; ok {
			continue
		}
		out = append(out, c)
	}
	return out
}

func callsToForceBatch(calls []batchCall) ([]string, []interface{}) {
	names := make([]string, len(calls))
	payloads := make([]interface{}, len(calls))
	for i, c := range calls {
		names[i] = c.name
		payloads[i] = c.payload
	}
	return names, payloads
}

func batchHasMessage(calls []batchCall) bool {
	for _, c := range calls {
		if c.name != "EthereumBeaconClient.submit" {
			return true
		}
	}
	return false
}

func batchHasV2(calls []batchCall) bool {
	for _, c := range calls {
		if c.name == "EthereumInboundQueueV2.submit" {
			return true
		}
	}
	return false
}

func batchHasV1(calls []batchCall) bool {
	for _, c := range calls {
		if c.name == "EthereumInboundQueue.submit" {
			return true
		}
	}
	return false
}

// peelBeacon removes EthereumBeaconClient.submit from calls (at most one).
func peelBeacon(calls []batchCall) (beacon *batchCall, rest []batchCall) {
	rest = make([]batchCall, 0, len(calls))
	for i := range calls {
		if calls[i].name == "EthereumBeaconClient.submit" && beacon == nil {
			b := calls[i]
			beacon = &b
			continue
		}
		rest = append(rest, calls[i])
	}
	return beacon, rest
}

// mustSplitBeaconFromV1Only is true when a beacon update would otherwise share a
// ForceBatch with V1 and no V2. That extrinsic always pays; bare LC can be free.
func mustSplitBeaconFromV1Only(calls []batchCall) bool {
	beacon, rest := peelBeacon(calls)
	return beacon != nil && batchHasV1(rest) && !batchHasV2(rest)
}
