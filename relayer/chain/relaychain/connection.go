// Copyright 2020 Snowfork
// SPDX-License-Identifier: LGPL-3.0-only

package relaychain

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"time"

	gsrpc "github.com/snowfork/go-substrate-rpc-client/v4"
	"github.com/snowfork/go-substrate-rpc-client/v4/signature"
	"github.com/snowfork/go-substrate-rpc-client/v4/types"
	"golang.org/x/sync/errgroup"

	log "github.com/sirupsen/logrus"
)

type Connection struct {
	endpoints   []string
	currentIdx  int
	mu          sync.Mutex
	kp          *signature.KeyringPair
	api         *gsrpc.SubstrateAPI
	metadata    types.Metadata
	genesisHash types.Hash
}

func NewConnection(endpoints []string, kp *signature.KeyringPair) *Connection {
	return &Connection{
		endpoints:  endpoints,
		currentIdx: rand.Intn(len(endpoints)),
		kp:         kp,
	}
}

func (co *Connection) endpoint() string {
	co.mu.Lock()
	defer co.mu.Unlock()
	return co.endpoints[co.currentIdx]
}

func (co *Connection) API() *gsrpc.SubstrateAPI {
	return co.api
}

func (co *Connection) Metadata() *types.Metadata {
	return &co.metadata
}

func (co *Connection) Keypair() *signature.KeyringPair {
	return co.kp
}

func (co *Connection) connectToEndpoint(endpoint string) (*gsrpc.SubstrateAPI, *types.Metadata, types.Hash, error) {
	api, err := gsrpc.NewSubstrateAPI(endpoint)
	if err != nil {
		return nil, nil, types.Hash{}, err
	}
	meta, err := api.RPC.State.GetMetadataLatest()
	if err != nil {
		return nil, nil, types.Hash{}, err
	}
	genesisHash, err := api.RPC.Chain.GetBlockHash(0)
	if err != nil {
		return nil, nil, types.Hash{}, err
	}
	return api, meta, genesisHash, nil
}

func (co *Connection) Connect(_ context.Context) error {
	var lastErr error
	for _, idx := range rand.Perm(len(co.endpoints)) {
		endpoint := co.endpoints[idx]

		api, meta, genesisHash, err := co.connectToEndpoint(endpoint)
		if err != nil {
			log.WithFields(log.Fields{
				"endpoint": endpoint,
				"error":    err,
			}).Warn("Failed to connect to relay chain endpoint")
			lastErr = err
			continue
		}

		co.api = api
		co.metadata = *meta
		co.genesisHash = genesisHash
		co.currentIdx = idx

		log.WithFields(log.Fields{
			"endpoint":    endpoint,
			"metaVersion": meta.Version,
		}).Info("Connected to chain")

		return nil
	}
	return fmt.Errorf("failed to connect to any relay chain endpoint: %w", lastErr)
}

func (co *Connection) ConnectWithHeartBeat(ctx context.Context, eg *errgroup.Group, heartBeat time.Duration) error {
	err := co.Connect(ctx)
	if err != nil {
		return err
	}

	if heartBeat.Abs() > 0 {
		ticker := time.NewTicker(heartBeat)

		eg.Go(func() error {
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					_, err := co.API().RPC.System.Version()
					if err != nil {
						log.WithField("endpoint", co.endpoint()).Error("Connection heartbeat failed")
						co.Reconnect()
					}
				}
			}
		})
	}

	return nil
}

func (co *Connection) Reconnect() error {
	if len(co.endpoints) <= 1 {
		return nil
	}
	co.mu.Lock()
	startIdx := co.currentIdx
	co.mu.Unlock()

	for i := 1; i < len(co.endpoints); i++ {
		idx := (startIdx + i) % len(co.endpoints)
		endpoint := co.endpoints[idx]

		api, meta, genesisHash, err := co.connectToEndpoint(endpoint)
		if err != nil {
			log.WithFields(log.Fields{
				"endpoint": endpoint,
				"error":    err,
			}).Warn("Failed to reconnect to relay chain endpoint")
			continue
		}

		co.mu.Lock()
		log.WithFields(log.Fields{
			"from": co.endpoints[co.currentIdx],
			"to":   endpoint,
		}).Info("Switched relay chain endpoint")

		co.api = api
		co.metadata = *meta
		co.genesisHash = genesisHash
		co.currentIdx = idx
		co.mu.Unlock()
		return nil
	}
	return fmt.Errorf("failed to reconnect to any relay chain endpoint")
}

func (co *Connection) Close() {
	// TODO: Fix design issue in GSRPC preventing on-demand closing of connections
}

func (conn *Connection) GetMMRRootHash(blockHash types.Hash) (types.Hash, error) {
	mmrRootHashKey, err := types.CreateStorageKey(conn.Metadata(), "Mmr", "RootHash", nil, nil)
	if err != nil {
		return types.Hash{}, fmt.Errorf("create storage key: %w", err)
	}
	var mmrRootHash types.Hash
	ok, err := conn.API().RPC.State.GetStorage(mmrRootHashKey, &mmrRootHash, blockHash)
	if err != nil {
		return types.Hash{}, fmt.Errorf("query storage for mmr root hash at block %v: %w", blockHash.Hex(), err)
	}
	if !ok {
		return types.Hash{}, fmt.Errorf("Mmr.RootHash storage item does not exist")
	}
	return mmrRootHash, nil
}

func (co *Connection) GenerateProofForBlock(
	blockNumber uint64,
	latestBeefyBlockHash types.Hash,
) (types.GenerateMMRProofResponse, error) {
	log.WithFields(log.Fields{
		"blockNumber": blockNumber,
		"blockHash":   latestBeefyBlockHash.Hex(),
	}).Debug("Getting MMR Leaf for block...")

	proofResponse, err := co.API().RPC.MMR.GenerateProof(uint32(blockNumber), latestBeefyBlockHash)
	if err != nil {
		return types.GenerateMMRProofResponse{}, err
	}

	var proofItemsHex = []string{}
	for _, item := range proofResponse.Proof.Items {
		proofItemsHex = append(proofItemsHex, item.Hex())
	}

	log.WithFields(log.Fields{
		"BlockHash": proofResponse.BlockHash.Hex(),
		"Leaf": log.Fields{
			"ParentNumber":   proofResponse.Leaf.ParentNumberAndHash.ParentNumber,
			"ParentHash":     proofResponse.Leaf.ParentNumberAndHash.Hash.Hex(),
			"ParachainHeads": proofResponse.Leaf.ParachainHeads.Hex(),
			"NextAuthoritySet": log.Fields{
				"Id":   proofResponse.Leaf.BeefyNextAuthoritySet.ID,
				"Len":  proofResponse.Leaf.BeefyNextAuthoritySet.Len,
				"Root": proofResponse.Leaf.BeefyNextAuthoritySet.Root.Hex(),
			},
		},
		"Proof": log.Fields{
			"LeafIndex": proofResponse.Proof.LeafIndex,
			"LeafCount": proofResponse.Proof.LeafCount,
			"Items":     proofItemsHex,
		},
	}).Debug("Generated MMR proof")

	return proofResponse, nil
}

type ParaHead struct {
	ParaID uint32
	Data   types.Bytes
}

func (co *Connection) FetchParachainHead(relayBlockhash types.Hash, paraID uint32, header *types.Header) (bool, error) {
	encodedParaID, err := types.EncodeToBytes(paraID)
	if err != nil {
		return false, err
	}

	storageKey, err := types.CreateStorageKey(co.Metadata(), "Paras", "Heads", encodedParaID, nil)
	if err != nil {
		return false, err
	}

	var headerBytes types.Bytes
	ok, err := co.API().RPC.State.GetStorage(storageKey, &headerBytes, relayBlockhash)
	if err != nil {
		return false, err
	}

	if !ok {
		return false, nil
	}

	if err := types.DecodeFromBytes(headerBytes, header); err != nil {
		return false, err
	}

	return true, nil
}

func (co *Connection) IsParachainRegistered(relayBlockHash types.Hash, paraID uint32) (bool, error) {
	var header types.Header
	ok, err := co.FetchParachainHead(relayBlockHash, paraID, &header)
	if err != nil {
		return false, fmt.Errorf("fetch parachain header: %w", err)
	}
	return ok, nil
}

func (co *Connection) FetchMMRLeafCount(relayBlockhash types.Hash) (uint64, error) {
	mmrLeafCountKey, err := types.CreateStorageKey(co.Metadata(), "Mmr", "NumberOfLeaves", nil, nil)
	if err != nil {
		return 0, err
	}
	var mmrLeafCount uint64

	ok, err := co.API().RPC.State.GetStorage(mmrLeafCountKey, &mmrLeafCount, relayBlockhash)
	if err != nil {
		return 0, err
	}

	if !ok {
		return 0, fmt.Errorf("MMR Leaf Count Not Found")
	}

	log.WithFields(log.Fields{
		"mmrLeafCount": mmrLeafCount,
	}).Info("MMR Leaf Count")

	return mmrLeafCount, nil
}

func (co *Connection) fetchKeys(keyPrefix []byte, blockHash types.Hash) ([]types.StorageKey, error) {
	const pageSize = 200
	var startKey *types.StorageKey

	if pageSize < 1 {
		return nil, fmt.Errorf("page size cannot be zero")
	}

	var results []types.StorageKey
	log.WithFields(log.Fields{
		"keyPrefix": keyPrefix,
		"blockHash": blockHash.Hex(),
		"pageSize":  pageSize,
	}).Trace("Fetching paged keys.")

	pageIndex := 0
	for {
		response, err := co.API().RPC.State.GetKeysPaged(keyPrefix, pageSize, startKey, blockHash)
		if err != nil {
			return nil, err
		}

		log.WithFields(log.Fields{
			"keysInPage": len(response),
			"pageIndex":  pageIndex,
		}).Trace("Fetched a page of keys.")

		results = append(results, response...)
		if uint32(len(response)) < pageSize {
			break
		} else {
			startKey = &response[len(response)-1]
			pageIndex++
		}
	}

	log.WithFields(log.Fields{
		"totalNumKeys":  len(results),
		"totalNumPages": pageIndex + 1,
	}).Trace("Fetching of paged keys complete.")

	return results, nil
}

// Offset of encoded para id in storage key.
// The key is of this format:
//
//	ParaId: u32
//	Key: hash_twox_128("Paras") + hash_twox_128("Heads") + hash_twox_64(ParaId) + Encode(ParaId)
const ParaIDOffset = 16 + 16 + 8

// Fetch heads for all Paras. Included are parachains and parathreads.
func (co *Connection) FetchParasHeads(blockHash types.Hash) ([]ParaHead, error) {
	keyPrefix := types.CreateStorageKeyPrefix("Paras", "Heads")
	keys, err := co.fetchKeys(keyPrefix, blockHash)
	if err != nil {
		log.WithError(err).Error("Failed to get all parachain keys")
		return nil, err
	}

	log.WithFields(log.Fields{
		"numKeys":          len(keys),
		"storageKeyPrefix": fmt.Sprintf("%#x", keyPrefix),
		"block":            blockHash.Hex(),
	}).Trace("Found keys for Paras.Heads storage map")

	changeSets, err := co.API().RPC.State.QueryStorageAt(keys, blockHash)
	if err != nil {
		log.WithError(err).Error("Failed to get all parachain headers")
		return nil, err
	}

	heads := make([]ParaHead, 0, 32)
	for _, changeSet := range changeSets {
		for _, change := range changeSet.Changes {
			if change.StorageData.IsNone() {
				continue
			}

			var paraID uint32
			if err := types.DecodeFromBytes(change.StorageKey[ParaIDOffset:], &paraID); err != nil {
				log.WithError(err).Error("Failed to decode parachain ID")
				return nil, err
			}

			_, headDataWrapped := change.StorageData.Unwrap()

			var headData types.Bytes
			if err := types.DecodeFromBytes(headDataWrapped, &headData); err != nil {
				log.WithError(err).Error("Failed to decode HeadData wrapper")
				return nil, err
			}

			heads = append(heads, ParaHead{
				ParaID: paraID,
				Data:   headData,
			})
		}
	}

	sort.SliceStable(heads, func(i int, j int) bool {
		return heads[i].ParaID < heads[j].ParaID
	})

	return heads, nil
}

// BeefyWhitelistedParathreads are parathreads that are not parachains but are whitelisted by BEEFY to be included in the MMR.
var BeefyWhitelistedParathreads = []uint32{3367}

// Matches polkadot_runtime_parachains::paras::MAX_PARA_HEADS / MIN_PARA_HEAD_LEN
// used by Paras::sorted_para_heads (fellowship runtimes#1342 / Polkadot 2.5.3).
const MaxParaHeads = 1024
const MinParaHeadLen = 64

// SortedParaHeadsForBeefy mirrors Paras::sorted_para_heads plus Polkadot's
// BEEFY_WHITELISTED_PARATHREADS re-insert (runtimes#1342):
// Heads → drop head.Data shorter than MinParaHeadLen → sort by ParaID →
// truncate to MaxParaHeads → ensure each whitelist id is present if it has a
// valid head in the input set (may push the list slightly past MaxParaHeads).
func SortedParaHeadsForBeefy(paraHeads []ParaHead) []ParaHead {
	byID := make(map[uint32]ParaHead, len(paraHeads))
	heads := make([]ParaHead, 0, len(paraHeads))
	for _, head := range paraHeads {
		byID[head.ParaID] = head
		if len(head.Data) < MinParaHeadLen {
			continue
		}
		heads = append(heads, head)
	}
	sort.SliceStable(heads, func(i, j int) bool {
		return heads[i].ParaID < heads[j].ParaID
	})
	if len(heads) > MaxParaHeads {
		heads = heads[:MaxParaHeads]
	}

	for _, id := range BeefyWhitelistedParathreads {
		head, ok := byID[id]
		if !ok || len(head.Data) < MinParaHeadLen {
			continue
		}
		pos := sort.Search(len(heads), func(i int) bool {
			return heads[i].ParaID >= id
		})
		if pos < len(heads) && heads[pos].ParaID == id {
			continue
		}
		heads = append(heads, ParaHead{})
		copy(heads[pos+1:], heads[pos:])
		heads[pos] = head
	}
	return heads
}

// Filters para heads to parachains only (pre-2.5.3 BEEFY leaf shape).
func (conn *Connection) FilterParachainHeads(paraHeads []ParaHead, relayChainBlockHash types.Hash) ([]ParaHead, error) {

	// fetch ids of parachains (not including parathreads)
	var parachainIDs []uint32
	parachainsKey, err := types.CreateStorageKey(conn.Metadata(), "Paras", "Parachains", nil, nil)
	if err != nil {
		return nil, err
	}

	_, err = conn.API().RPC.State.GetStorage(parachainsKey, &parachainIDs, relayChainBlockHash)
	if err != nil {
		return nil, err
	}

	// create a set of parachains
	parachains := make(map[uint32]struct{}, len(parachainIDs))
	for _, parachain := range parachainIDs {
		parachains[parachain] = struct{}{}
	}

	// Get the runtime spec version for the current block
	runtimeVersion, err := conn.API().RPC.State.GetRuntimeVersion(relayChainBlockHash)
	if err != nil {
		return nil, err
	}

	// If the runtime version is v2.0.7 use the whitelisted parathreads
	// TODO: remove after enacted: https://polkadot.subsquare.io/referenda/1840
	if runtimeVersion.SpecName == "polkadot" && runtimeVersion.SpecVersion >= 2_000_007 {
		// add whitelisted parathreads (deduplicating automatically via map)
		for _, whitelistedID := range BeefyWhitelistedParathreads {
			parachains[whitelistedID] = struct{}{}
		}
	}

	// paraHeads is a superset that includes both parachains and parathreads. Filtering paraHeads will
	// include only parachains and the whitelisted parathreads. This is necessary to mirror the logic in https://github.com/polkadot-fellows/runtimes/pull/1073
	// Meanwhile, whitelisted parathreads that are not present in Paras.Heads will be filtered out.
	// As a result, the hard-coded whitelisted parathreads intended for mainnet will be effectively filtered out on testnet.
	heads := make([]ParaHead, 0, len(paraHeads))
	for _, head := range paraHeads {
		if _, ok := parachains[head.ParaID]; ok {
			heads = append(heads, head)
		}
	}
	return heads, nil
}

// The process for finalizing a backed parachain header times out after these many blocks
const FinalizationTimeout = 8
