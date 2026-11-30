package parachain

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/snowfork/go-substrate-rpc-client/v4/rpc/author"
	"github.com/snowfork/go-substrate-rpc-client/v4/types"
	"github.com/snowfork/snowbridge/relayer/relays/beacon/header/syncer/scale"
	"github.com/snowfork/snowbridge/relayer/relays/beacon/state"

	"github.com/ethereum/go-ethereum/common"
	log "github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

type ChainWriter interface {
	BatchCall(ctx context.Context, extrinsic []string, calls []interface{}) error
	ForceBatch(ctx context.Context, extrinsic []string, calls []interface{}) error
	WriteToParachainAndRateLimit(ctx context.Context, extrinsicName string, payload ...interface{}) error
	WriteToParachainAndWatch(ctx context.Context, extrinsicName string, payload ...interface{}) error
	GetLastFinalizedHeaderState() (state.FinalizedHeader, error)
	GetLastFinalizedHeaderStateAtBestBlock() (state.FinalizedHeader, error)
	GetFinalizedStateByStorageKey(key string) (scale.BeaconState, error)
	GetLastBasicChannelBlockNumber() (uint64, error)
	GetLastBasicChannelNonceByAddress(address common.Address) (uint64, error)
	GetFinalizedHeaderStateByBlockRoot(blockRoot types.H256) (state.FinalizedHeader, error)
	GetLastFinalizedStateIndex() (types.U32, error)
	GetFinalizedBeaconRootByIndex(index uint32) (types.H256, error)
	GetLatestSyncCommitteeUpdatePeriod() (uint64, error)
	HasNextSyncCommittee() (bool, error)
	HasPendingExtrinsic(extrinsicName string) (bool, error)
	MaxWatchedExtrinsics() int64
}

type ParachainWriter struct {
	conn                 *Connection
	nonce                uint32
	pool                 *ExtrinsicPool
	genesisHash          types.Hash
	maxWatchedExtrinsics int64
	tip                  uint64
	mu                   sync.Mutex
}

// SetTip sets the tip (in the parachain's native token base units) attached to
// every extrinsic signed by this writer. Defaults to 0. A non-zero tip raises the
// extrinsic's block-inclusion priority. Call before Start.
func (wr *ParachainWriter) SetTip(tip uint64) {
	wr.tip = tip
}

func NewParachainWriter(
	conn *Connection,
	maxWatchedExtrinsics int64,
) *ParachainWriter {
	return &ParachainWriter{
		conn:                 conn,
		maxWatchedExtrinsics: maxWatchedExtrinsics,
	}
}

func (wr *ParachainWriter) Start(ctx context.Context, eg *errgroup.Group) error {
	err := wr.conn.ConnectWithHeartBeat(ctx, eg, time.Second*60)
	if err != nil {
		return err
	}
	nonce, err := wr.queryAccountNonce()
	if err != nil {
		return err
	}

	wr.nonce = nonce

	genesisHash, err := wr.conn.API().RPC.Chain.GetBlockHash(0)
	if err != nil {
		return err
	}
	wr.genesisHash = genesisHash

	wr.pool = NewExtrinsicPool(eg, wr.conn, wr.maxWatchedExtrinsics)

	return nil
}

func (wr *ParachainWriter) BatchCall(ctx context.Context, extrinsic []string, calls []interface{}) error {
	batchSize := int(wr.maxWatchedExtrinsics)
	var j int
	for i := 0; i < len(calls); i += batchSize {
		j += batchSize
		if j > len(calls) {
			j = len(calls)
		}
		slicedCalls := append([]interface{}{}, calls[i:j]...)
		encodedCalls := make([]types.Call, len(slicedCalls))
		for k := range slicedCalls {
			call, err := wr.prepCall(extrinsic[k], slicedCalls[k])
			if err != nil {
				return err
			}
			encodedCalls[k] = *call
		}
		err := wr.WriteToParachainAndWatch(ctx, "Utility.batch_all", encodedCalls)
		if err != nil {
			return fmt.Errorf("batch call failed: %w", err)
		}
	}
	return nil
}

func (wr *ParachainWriter) ForceBatch(ctx context.Context, extrinsic []string, calls []interface{}) error {
	batchSize := int(wr.maxWatchedExtrinsics)
	var j int
	for i := 0; i < len(calls); i += batchSize {
		j += batchSize
		if j > len(calls) {
			j = len(calls)
		}
		slicedCalls := append([]interface{}{}, calls[i:j]...)
		encodedCalls := make([]types.Call, len(slicedCalls))
		for k := range slicedCalls {
			call, err := wr.prepCall(extrinsic[i+k], slicedCalls[k])
			if err != nil {
				return err
			}
			encodedCalls[k] = *call
		}
		err := wr.WriteToParachainAndWatch(ctx, "Utility.force_batch", encodedCalls)
		if err != nil {
			return fmt.Errorf("force batch call failed: %w", err)
		}
	}
	return nil
}

func (wr *ParachainWriter) WriteToParachainAndRateLimit(ctx context.Context, extrinsicName string, payload ...interface{}) error {
	wr.mu.Lock()
	defer wr.mu.Unlock()

	extI, err := wr.prepExtrinstic(ctx, extrinsicName, payload...)
	if err != nil {
		return err
	}

	callback := func(h types.Hash) error { return nil }

	err = wr.pool.WaitForSubmitAndWatch(ctx, extI, callback)
	if err != nil {
		return err
	}

	wr.nonce = wr.nonce + 1

	return nil
}

func (wr *ParachainWriter) WriteToParachainAndWatch(ctx context.Context, extrinsicName string, payload ...interface{}) error {
	wr.mu.Lock()
	defer wr.mu.Unlock()

	sub, err := wr.writeToParachain(ctx, extrinsicName, payload...)
	if err != nil {
		return err
	}

	wr.nonce = wr.nonce + 1

	defer sub.Unsubscribe()

	for {
		select {
		case status := <-sub.Chan():
			if status.IsDropped || status.IsInvalid || status.IsUsurped || status.IsFinalityTimeout {
				return fmt.Errorf("parachain write status was dropped, invalid, usurped or finality timed out")
			}
			if status.IsFinalized {
				log.WithFields(log.Fields{
					"extrinsic": extrinsicName, "block": status.AsFinalized}).Debug("extrinsic finalized")
				return nil
			}
		case err = <-sub.Err():
			return err
		case <-ctx.Done():
			return nil
		}
	}
}

func (wr *ParachainWriter) GetLastBasicChannelBlockNumber() (uint64, error) {
	return wr.getNumberFromParachain("EthereumInboundQueue", "LatestVerifiedBlockNumber")
}

func (wr *ParachainWriter) GetLatestSyncCommitteeUpdatePeriod() (uint64, error) {
	return wr.getNumberFromParachain("EthereumBeaconClient", "LatestSyncCommitteeUpdatePeriod")
}

// HasNextSyncCommittee reports whether NextSyncCommittee is present in storage.
// force_checkpoint kills this value; LatestSyncCommitteeUpdatePeriod alone is not
// a reliable signal that the next committee has been imported.
func (wr *ParachainWriter) HasNextSyncCommittee() (bool, error) {
	key, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumBeaconClient", "NextSyncCommittee", nil, nil)
	if err != nil {
		return false, fmt.Errorf("create storage key for NextSyncCommittee: %w", err)
	}
	raw, err := wr.conn.API().RPC.State.GetStorageRawLatest(key)
	if err != nil {
		return false, fmt.Errorf("read NextSyncCommittee storage: %w", err)
	}
	return raw != nil && len(*raw) > 0, nil
}
func (wr *ParachainWriter) GetLastBasicChannelNonceByAddresses(addresses []common.Address) (map[common.Address]uint64, error) {
	addressNonceMap := make(map[common.Address]uint64, len(addresses))

	for _, address := range addresses {
		nonce, err := wr.GetLastBasicChannelNonceByAddress(address)
		if err != nil {
			return addressNonceMap, fmt.Errorf("fetch basic channel nonce for address %s: %w", address, err)
		}

		addressNonceMap[address] = uint64(nonce)
	}

	return addressNonceMap, nil
}

func (wr *ParachainWriter) GetLastBasicChannelNonceByAddress(address common.Address) (uint64, error) {
	key, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumInboundQueue", "Nonce", address[:], nil)
	if err != nil {
		return 0, fmt.Errorf("create storage key for basic channel nonces: %w", err)
	}

	var nonce types.U64
	_, err = wr.conn.API().RPC.State.GetStorageLatest(key, &nonce)
	if err != nil {
		return 0, fmt.Errorf("get storage for latest basic channel nonces (err): %w", err)
	}

	return uint64(nonce), nil
}

func (wr *ParachainWriter) GetLastFinalizedHeaderState() (state.FinalizedHeader, error) {
	finalizedState, err := wr.GetFinalizedStateByStorageKey("LatestFinalizedBlockRoot")
	if err != nil {
		return state.FinalizedHeader{}, fmt.Errorf("fetch FinalizedBeaconState: %w", err)
	}
	initialCheckpointState, err := wr.GetFinalizedStateByStorageKey("InitialCheckpointRoot")
	if err != nil {
		return state.FinalizedHeader{}, fmt.Errorf("fetch InitialBeaconState: %w", err)
	}

	return state.FinalizedHeader{
		BeaconSlot:            uint64(finalizedState.Slot.Int64()),
		BeaconBlockRoot:       common.Hash(finalizedState.BlockRoot),
		InitialCheckpointSlot: uint64(initialCheckpointState.Slot.Int64()),
		InitialCheckpointRoot: common.Hash(initialCheckpointState.BlockRoot),
	}, nil
}

// GetLastFinalizedHeaderStateAtBestBlock returns the latest finalized beacon header state
// queried from the best (non-finalized) parachain block, rather than the finalized block.
func (wr *ParachainWriter) GetLastFinalizedHeaderStateAtBestBlock() (state.FinalizedHeader, error) {
	// Get the best block hash (latest block, not finalized)
	bestBlockHash, err := wr.conn.API().RPC.Chain.GetBlockHashLatest()
	if err != nil {
		return state.FinalizedHeader{}, fmt.Errorf("get best block hash: %w", err)
	}

	finalizedState, err := wr.getFinalizedStateByStorageKeyAtBlock("LatestFinalizedBlockRoot", bestBlockHash)
	if err != nil {
		return state.FinalizedHeader{}, fmt.Errorf("fetch FinalizedBeaconState at best block: %w", err)
	}
	initialCheckpointState, err := wr.getFinalizedStateByStorageKeyAtBlock("InitialCheckpointRoot", bestBlockHash)
	if err != nil {
		return state.FinalizedHeader{}, fmt.Errorf("fetch InitialBeaconState at best block: %w", err)
	}

	return state.FinalizedHeader{
		BeaconSlot:            uint64(finalizedState.Slot.Int64()),
		BeaconBlockRoot:       common.Hash(finalizedState.BlockRoot),
		InitialCheckpointSlot: uint64(initialCheckpointState.Slot.Int64()),
		InitialCheckpointRoot: common.Hash(initialCheckpointState.BlockRoot),
	}, nil
}

func (wr *ParachainWriter) getFinalizedStateByStorageKeyAtBlock(key string, blockHash types.Hash) (scale.BeaconState, error) {
	storageRootKey, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumBeaconClient", key, nil, nil)
	if err != nil {
		return scale.BeaconState{}, fmt.Errorf("create storage key: %w", err)
	}

	var storageRoot types.H256
	_, err = wr.conn.API().RPC.State.GetStorage(storageRootKey, &storageRoot, blockHash)
	if err != nil {
		return scale.BeaconState{}, fmt.Errorf("fetch storage root: %w", err)
	}

	storageStateKey, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumBeaconClient", "FinalizedBeaconState", storageRoot[:], nil)
	if err != nil {
		return scale.BeaconState{}, fmt.Errorf("create storage key for FinalizedBeaconState: %w", err)
	}
	var compactBeaconState scale.CompactBeaconState
	_, err = wr.conn.API().RPC.State.GetStorage(storageStateKey, &compactBeaconState, blockHash)
	if err != nil {
		return scale.BeaconState{}, fmt.Errorf("fetch FinalizedBeaconState: %w", err)
	}
	return scale.BeaconState{BlockRoot: storageRoot, CompactBeaconState: scale.CompactBeaconState{
		Slot:           compactBeaconState.Slot,
		BlockRootsRoot: compactBeaconState.BlockRootsRoot,
	}}, nil
}

func (wr *ParachainWriter) GetFinalizedStateByStorageKey(key string) (scale.BeaconState, error) {
	storageRootKey, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumBeaconClient", key, nil, nil)
	if err != nil {
		return scale.BeaconState{}, fmt.Errorf("create storage key: %w", err)
	}

	var storageRoot types.H256
	_, err = wr.conn.API().RPC.State.GetStorageLatest(storageRootKey, &storageRoot)
	if err != nil {
		return scale.BeaconState{}, fmt.Errorf("fetch storage root: %w", err)
	}

	storageStateKey, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumBeaconClient", "FinalizedBeaconState", storageRoot[:], nil)
	if err != nil {
		return scale.BeaconState{}, fmt.Errorf("create storage key for FinalizedBeaconState: %w", err)
	}
	var compactBeaconState scale.CompactBeaconState
	_, err = wr.conn.API().RPC.State.GetStorageLatest(storageStateKey, &compactBeaconState)
	if err != nil {
		return scale.BeaconState{}, fmt.Errorf("fetch FinalizedBeaconState: %w", err)
	}
	return scale.BeaconState{BlockRoot: storageRoot, CompactBeaconState: scale.CompactBeaconState{
		Slot:           compactBeaconState.Slot,
		BlockRootsRoot: compactBeaconState.BlockRootsRoot,
	}}, nil
}

func (wr *ParachainWriter) GetFinalizedHeaderStateByBlockRoot(blockRoot types.H256) (state.FinalizedHeader, error) {
	finalizedBeaconStateKey, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumBeaconClient", "FinalizedBeaconState", blockRoot[:], nil)
	if err != nil {
		return state.FinalizedHeader{}, fmt.Errorf("create storage key for FinalizedBeaconState: %w", err)
	}
	var compactBeaconState scale.CompactBeaconState
	_, err = wr.conn.API().RPC.State.GetStorageLatest(finalizedBeaconStateKey, &compactBeaconState)
	if err != nil {
		return state.FinalizedHeader{}, fmt.Errorf("fetch FinalizedBeaconState: %w", err)
	}
	if compactBeaconState.Slot.Int64() == 0 {
		return state.FinalizedHeader{}, fmt.Errorf("FinalizedBeaconState not exist at %s", blockRoot.Hex())
	}

	return state.FinalizedHeader{
		BeaconSlot:      uint64(compactBeaconState.Slot.Int64()),
		BeaconBlockRoot: common.Hash(blockRoot),
	}, nil
}

func (wr *ParachainWriter) writeToParachain(ctx context.Context, extrinsicName string, payload ...interface{}) (*author.ExtrinsicStatusSubscription, error) {
	if chainNonce, qErr := wr.queryAccountNonce(); qErr == nil && chainNonce > wr.nonce {
		wr.nonce = chainNonce
	}

	extI, err := wr.prepExtrinstic(ctx, extrinsicName, payload...)
	if err != nil {
		return nil, err
	}

	sub, err := wr.conn.API().RPC.Author.SubmitAndWatchExtrinsic(*extI)
	if err != nil {
		enc, encErr := types.EncodeToHexString(*extI)
		fields := log.Fields{"extrinsic": extrinsicName}
		if encErr == nil {
			fields["hexBytes"] = len(enc) / 2
			var info interface{}
			if qErr := wr.conn.API().Client.Call(&info, "payment_queryInfo", enc); qErr == nil {
				fields["queryInfo"] = info
			}
			var dry interface{}
			if dErr := wr.conn.API().Client.Call(&dry, "system_dryRun", enc); dErr == nil {
				fields["dryRun"] = dry
			}
			// Intentionally no author_submitExtrinsic: a raw resubmit can land the
			// extrinsic unwatched if SubmitAndWatch already broadcast it.
		} else {
			fields["encodeError"] = encErr.Error()
		}
		log.WithError(err).WithFields(fields).Error("parachain submit rejected")
		if syncErr := wr.resyncNonce(); syncErr != nil {
			return nil, fmt.Errorf("%w (also failed to resync nonce: %v)", err, syncErr)
		}
		return nil, err
	}

	return sub, nil
}

// resyncNonce adopts the on-chain account nonce after a rejected submit.
// An external extrinsic from this same key (for example a manual reward claim)
// spends a nonce this process never increments, and the cached value then
// stays stale. The caller holds wr.mu, and the nonce is incremented only after
// a subscription is returned, so nothing from this writer is in flight.
func (wr *ParachainWriter) resyncNonce() error {
	nonce, err := wr.queryAccountNonce()
	if err != nil {
		return err
	}
	if nonce == wr.nonce {
		return nil
	}
	log.WithFields(log.Fields{
		"cached": wr.nonce,
		"chain":  nonce,
	}).Warn("resyncing parachain account nonce from chain")
	wr.nonce = nonce
	return nil
}

func (wr *ParachainWriter) queryAccountNonce() (uint32, error) {
	key, err := types.CreateStorageKey(wr.conn.Metadata(), "System", "Account", wr.conn.Keypair().PublicKey, nil)
	if err != nil {
		return 0, err
	}

	var accountInfo types.AccountInfo
	ok, err := wr.conn.API().RPC.State.GetStorageLatest(key, &accountInfo)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("no account info found for %s", wr.conn.Keypair().Address)
	}

	return uint32(accountInfo.Nonce), nil
}

func (wr *ParachainWriter) prepExtrinstic(ctx context.Context, extrinsicName string, payload ...interface{}) (*types.Extrinsic, error) {
	meta, err := wr.conn.API().RPC.State.GetMetadataLatest()
	if err != nil {
		return nil, err
	}

	c, err := types.NewCall(meta, extrinsicName, payload...)
	if err != nil {
		return nil, err
	}

	latestHash, err := wr.conn.API().RPC.Chain.GetFinalizedHead()
	if err != nil {
		return nil, err
	}

	latestBlock, err := wr.conn.API().RPC.Chain.GetBlock(latestHash)
	if err != nil {
		return nil, err
	}

	ext := types.NewExtrinsic(c)
	era := NewMortalEra(uint64(latestBlock.Block.Header.Number))

	genesisHash, err := wr.conn.API().RPC.Chain.GetBlockHash(0)
	if err != nil {
		return nil, err
	}

	rv, err := wr.conn.API().RPC.State.GetRuntimeVersionLatest()
	if err != nil {
		return nil, err
	}

	o := types.SignatureOptions{
		BlockHash:          latestHash,
		Era:                era,
		GenesisHash:        genesisHash,
		Nonce:              types.NewUCompactFromUInt(uint64(wr.nonce)),
		SpecVersion:        rv.SpecVersion,
		Tip:                types.NewUCompactFromUInt(wr.tip),
		TransactionVersion: rv.TransactionVersion,
	}

	extI := ext

	err = extI.Sign(*wr.conn.Keypair(), o)
	if err != nil {
		return nil, err
	}

	return &extI, nil
}

// EncodeRuntimeCall SCALE-encodes the RuntimeCall that ForceBatch would submit
// for this extrinsic, without signing or broadcasting it.
func (wr *ParachainWriter) EncodeRuntimeCall(extrinsicName string, payload interface{}) ([]byte, error) {
	call, err := wr.prepCall(extrinsicName, payload)
	if err != nil {
		return nil, err
	}
	encoded, err := types.EncodeToBytes(call)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", extrinsicName, err)
	}
	return encoded, nil
}

func (wr *ParachainWriter) prepCall(extrinsicName string, payload ...interface{}) (*types.Call, error) {
	meta, err := wr.conn.API().RPC.State.GetMetadataLatest()
	if err != nil {
		return nil, err
	}

	c, err := types.NewCall(meta, extrinsicName, payload...)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (wr *ParachainWriter) getHashFromParachain(pallet, storage string) (common.Hash, error) {
	key, err := types.CreateStorageKey(wr.conn.Metadata(), pallet, storage, nil, nil)
	if err != nil {
		return common.Hash{}, fmt.Errorf("create storage key for %s:%s: %w", pallet, storage, err)
	}

	var hash types.H256
	_, err = wr.conn.API().RPC.State.GetStorageLatest(key, &hash)
	if err != nil {
		return common.Hash{}, fmt.Errorf("get storage for %s:%s (err): %w", pallet, storage, err)
	}

	return common.HexToHash(hash.Hex()), nil
}

func (wr *ParachainWriter) getNumberFromParachain(pallet, storage string) (uint64, error) {
	key, err := types.CreateStorageKey(wr.conn.Metadata(), pallet, storage, nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create storage key for %s:%s: %w", pallet, storage, err)
	}

	var number types.U64
	_, err = wr.conn.API().RPC.State.GetStorageLatest(key, &number)
	if err != nil {
		return 0, fmt.Errorf("get storage for %s:%s (err): %w", pallet, storage, err)
	}

	return uint64(number), nil
}

func (wr *ParachainWriter) GetLastFinalizedStateIndex() (types.U32, error) {
	var index types.U32
	key, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumBeaconClient", "FinalizedBeaconStateIndex", nil, nil)
	if err != nil {
		return index, fmt.Errorf("create storage key for FinalizedBeaconStateIndex: %w", err)
	}

	_, err = wr.conn.API().RPC.State.GetStorageLatest(key, &index)
	if err != nil {
		return index, fmt.Errorf("get storage for FinalizedBeaconStateIndex (err): %w", err)
	}

	return index, nil
}

func (wr *ParachainWriter) GetFinalizedBeaconRootByIndex(index uint32) (types.H256, error) {
	var beaconRoot types.H256
	encodedIndex, err := types.EncodeToBytes(types.NewU32(index))
	if err != nil {
		return beaconRoot, fmt.Errorf("get finalized beacon root encode index error: %w", err)
	}
	key, err := types.CreateStorageKey(wr.conn.Metadata(), "EthereumBeaconClient", "FinalizedBeaconStateMapping", encodedIndex, nil)
	if err != nil {
		return beaconRoot, fmt.Errorf("create storage key for FinalizedBeaconStateMapping: %w", err)
	}

	_, err = wr.conn.API().RPC.State.GetStorageLatest(key, &beaconRoot)
	if err != nil {
		return beaconRoot, fmt.Errorf("get storage for FinalizedBeaconStateMapping (err): %w", err)
	}

	return beaconRoot, nil
}

// HasPendingExtrinsic checks if there is already a pending extrinsic in the transaction pool
// for the given extrinsic name (e.g. "EthereumBeaconClient.submit"). This is used to avoid
// submitting duplicate extrinsics when another relayer has already submitted one that hasn't
// been included in a block yet.
func (wr *ParachainWriter) HasPendingExtrinsic(extrinsicName string) (bool, error) {
	meta, err := wr.conn.API().RPC.State.GetMetadataLatest()
	if err != nil {
		return false, fmt.Errorf("get metadata: %w", err)
	}

	// Get the call index for the target extrinsic so we can match against pending txs
	targetCall, err := types.NewCall(meta, extrinsicName)
	if err != nil {
		return false, fmt.Errorf("create call for %s: %w", extrinsicName, err)
	}
	targetIndex := targetCall.CallIndex

	pendingExts, err := wr.conn.API().RPC.Author.PendingExtrinsics()
	if err != nil {
		return false, fmt.Errorf("get pending extrinsics: %w", err)
	}

	for _, ext := range pendingExts {
		if ext.Method.CallIndex == targetIndex {
			return true, nil
		}
	}

	return false, nil
}

func (wr *ParachainWriter) MaxWatchedExtrinsics() int64 {
	return wr.maxWatchedExtrinsics
}
