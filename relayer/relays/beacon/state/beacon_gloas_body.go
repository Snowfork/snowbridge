package state

// The Gloas BeaconBlockBody and the execution proof taken out of it.
//
// EIP-7732 removes execution_payload from the body and replaces it with a builder's signed
// bid. The value Snowbridge proves is the bid's parent_block_hash, at generalized index 2856,
// which composes three containers:
//
//	body field 10 (signed_execution_payload_bid)  -> gindex 357
//	  SignedExecutionPayloadBid.message           x2 -> 714
//	    ExecutionPayloadBid.parent_block_hash     x4 -> 2856, depth 11
//
// Progressive merkleization and proofs use dynamic-ssz (see gloas_dynssz.go).

import (
	"fmt"
)

const (
	// GloasExecutionCommitmentGindex is the bid's parent_block_hash within BeaconBlockBody.
	GloasExecutionCommitmentGindex = 2856
)

// BeaconBlockBodyGloas is a ProgressiveContainer.
type BeaconBlockBodyGloas struct {
	RandaoReveal              []byte                          `ssz-index:"0" ssz-size:"96"`
	Eth1Data                  *Eth1Data                       `ssz-index:"1"`
	Graffiti                  []byte                          `ssz-index:"2" ssz-size:"32"`
	ProposerSlashings         []*ProposerSlashing             `ssz-index:"3" ssz-type:"progressive-list"`
	AttesterSlashings         []*AttesterSlashingGloas        `ssz-index:"4" ssz-type:"progressive-list"`
	Attestations              []*AttestationGloas             `ssz-index:"5" ssz-type:"progressive-list"`
	Deposits                  []*Deposit                      `ssz-index:"6" ssz-type:"progressive-list"`
	VoluntaryExits            []*SignedVoluntaryExit          `ssz-index:"7" ssz-type:"progressive-list"`
	SyncAggregate             *SyncAggregateMainnet           `ssz-index:"8"`
	BlsToExecutionChanges     []*SignedBLSToExecutionChange   `ssz-index:"9" ssz-type:"progressive-list"`
	SignedExecutionPayloadBid *SignedExecutionPayloadBidGloas `ssz-index:"10"`
	PayloadAttestations       []*PayloadAttestationGloas      `ssz-index:"11" ssz-type:"progressive-list"`
	ParentExecutionRequests   *ExecutionRequestsGloas         `ssz-index:"12"`
}

// SignedExecutionPayloadBidGloas is a classic 2-field Container (message + signature).
type SignedExecutionPayloadBidGloas struct {
	Message   *ExecutionPayloadBid
	Signature []byte `ssz-size:"96"`
}

type SignedBeaconBlockGloas struct {
	Message   *BeaconBlockGloas
	Signature []byte `ssz-size:"96"`
}

type BeaconBlockGloas struct {
	Slot          uint64
	ProposerIndex uint64
	ParentRoot    []byte `ssz-size:"32"`
	StateRoot     []byte `ssz-size:"32"`
	Body          *BeaconBlockBodyGloas
}

// GloasExecutionProof returns the leaf and branch proving the bid's parent_block_hash in an
// SSZ-encoded signed beacon block, and the body root they verify against.
func GloasExecutionProof(signedBlockSSZ []byte) (leaf [32]byte, branch [][32]byte, bodyRoot [32]byte, err error) {
	var signed SignedBeaconBlockGloas
	if err = gloasSSZ.UnmarshalSSZ(&signed, signedBlockSSZ); err != nil {
		return leaf, nil, bodyRoot, fmt.Errorf("decode block: %w", err)
	}
	tree, err := gloasSSZ.GetTree(signed.Message.Body)
	if err != nil {
		return leaf, nil, bodyRoot, fmt.Errorf("body tree: %w", err)
	}
	copy(bodyRoot[:], tree.Hash())
	proof, err := tree.Prove(GloasExecutionCommitmentGindex)
	if err != nil {
		return leaf, nil, bodyRoot, fmt.Errorf("prove gindex %d: %w", GloasExecutionCommitmentGindex, err)
	}
	copy(leaf[:], proof.Leaf)
	branch = make([][32]byte, len(proof.Hashes))
	for i, h := range proof.Hashes {
		copy(branch[i][:], h)
	}
	return leaf, branch, bodyRoot, nil
}
