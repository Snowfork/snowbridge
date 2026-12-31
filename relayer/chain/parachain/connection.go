// Copyright 2020 Snowfork
// SPDX-License-Identifier: LGPL-3.0-only

package parachain

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"

	gsrpc "github.com/snowfork/go-substrate-rpc-client/v4"
	"github.com/snowfork/go-substrate-rpc-client/v4/signature"
	"github.com/snowfork/go-substrate-rpc-client/v4/types"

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

func (co *Connection) API() *gsrpc.SubstrateAPI {
	return co.api
}

func (co *Connection) Metadata() *types.Metadata {
	return &co.metadata
}

func (co *Connection) Keypair() *signature.KeyringPair {
	return co.kp
}

func (co *Connection) endpoint() string {
	co.mu.Lock()
	defer co.mu.Unlock()
	return co.endpoints[co.currentIdx]
}

func NewConnection(endpoints []string, kp *signature.KeyringPair) *Connection {
	return &Connection{
		endpoints:  endpoints,
		currentIdx: rand.Intn(len(endpoints)),
		kp:         kp,
	}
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
			log.WithFields(logrus.Fields{
				"endpoint": endpoint,
				"error":    err,
			}).Warn("Failed to connect to parachain endpoint")
			lastErr = err
			continue
		}

		co.api = api
		co.metadata = *meta
		co.genesisHash = genesisHash
		co.currentIdx = idx

		log.WithFields(logrus.Fields{
			"endpoint":    endpoint,
			"metaVersion": meta.Version,
		}).Info("Connected to chain")

		return nil
	}
	return fmt.Errorf("failed to connect to any parachain endpoint: %w", lastErr)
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
			log.WithFields(logrus.Fields{
				"endpoint": endpoint,
				"error":    err,
			}).Warn("Failed to reconnect to parachain endpoint")
			continue
		}

		co.mu.Lock()
		log.WithFields(logrus.Fields{
			"from": co.endpoints[co.currentIdx],
			"to":   endpoint,
		}).Info("Switched parachain endpoint")

		co.api = api
		co.metadata = *meta
		co.genesisHash = genesisHash
		co.currentIdx = idx
		co.mu.Unlock()
		return nil
	}
	return fmt.Errorf("failed to reconnect to any parachain endpoint")
}

func (co *Connection) Close() {
	// TODO: Fix design issue in GSRPC preventing on-demand closing of connections
}

func (co *Connection) GenesisHash() types.Hash {
	return co.genesisHash
}

func (co *Connection) GetFinalizedHeader() (*types.Header, error) {
	finalizedHash, err := co.api.RPC.Chain.GetFinalizedHead()
	if err != nil {
		return nil, err
	}

	finalizedHeader, err := co.api.RPC.Chain.GetHeader(finalizedHash)
	if err != nil {
		return nil, err
	}

	return finalizedHeader, nil
}

func (co *Connection) GetLatestBlockNumber() (*types.BlockNumber, error) {
	latestBlock, err := co.api.RPC.Chain.GetBlockLatest()
	if err != nil {
		return nil, err
	}

	return &latestBlock.Block.Header.Number, nil
}

func (co *Connection) GenerateSubmitMessagePayload(payload *MessageV3) (interface{}, error) {
	// EventProof.Log on current Bridge Hub runtimes includes tx_index. MessageV2 drops it and
	// the extrinsic then fails SCALE decode in validate_transaction ("Bad input data" / codec
	// error). Always submit the V3 shape that matches EventProof.
	return ConvertToV3Message(payload)
}

const fetchKeysPageSize uint32 = 200

type pagedKeyFetcher func(prefix types.StorageKey, count uint32, startKey *types.StorageKey) ([]types.StorageKey, error)

func fetchKeysPaged(prefix types.StorageKey, pageSize uint32, fetch pagedKeyFetcher) ([]types.StorageKey, error) {
	var startKey *types.StorageKey
	var results []types.StorageKey
	for {
		page, err := fetch(prefix, pageSize, startKey)
		if err != nil {
			return nil, err
		}
		results = append(results, page...)
		if uint32(len(page)) < pageSize {
			break
		}
		last := page[len(page)-1]
		startKey = &last
	}
	return results, nil
}

// FetchKeys uses state_getKeysPaged because public RPCs reject state_getKeys as unsafe.
func (co *Connection) FetchKeys(keyPrefix types.StorageKey, blockHash types.Hash) ([]types.StorageKey, error) {
	return fetchKeysPaged(keyPrefix, fetchKeysPageSize, func(prefix types.StorageKey, count uint32, startKey *types.StorageKey) ([]types.StorageKey, error) {
		return co.API().RPC.State.GetKeysPaged(prefix, count, startKey, blockHash)
	})
}

func (co *Connection) FetchKeysLatest(keyPrefix types.StorageKey) ([]types.StorageKey, error) {
	latestHash, err := co.API().RPC.Chain.GetBlockHashLatest()
	if err != nil {
		return nil, err
	}
	return co.FetchKeys(keyPrefix, latestHash)
}
