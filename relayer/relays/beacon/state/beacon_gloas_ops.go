package state

// The operations carried in a Gloas BeaconBlockBody. The containers that Gloas leaves unchanged
// are the pre-Gloas types.

// AttestationDataGloas is a classic container.
type AttestationDataGloas struct {
	Slot            uint64
	Index           uint64
	BeaconBlockRoot []byte `ssz-size:"32"`
	Source          *Checkpoint
	Target          *Checkpoint
}

// AttestationGloas is a ProgressiveContainer of four active fields.
type AttestationGloas struct {
	AggregationBits []byte                `ssz-index:"0" ssz-type:"progressive-bitlist"`
	Data            *AttestationDataGloas `ssz-index:"1"`
	Signature       []byte                `ssz-index:"2" ssz-size:"96"`
	CommitteeBits   []byte                `ssz-index:"3" ssz-size:"8"`
}

// IndexedAttestationGloas is a ProgressiveContainer of three active fields.
type IndexedAttestationGloas struct {
	AttestingIndices []uint64              `ssz-index:"0" ssz-type:"progressive-list"`
	Data             *AttestationDataGloas `ssz-index:"1"`
	Signature        []byte                `ssz-index:"2" ssz-size:"96"`
}

type AttesterSlashingGloas struct {
	Attestation1 *IndexedAttestationGloas
	Attestation2 *IndexedAttestationGloas
}

type PayloadAttestationDataGloas struct {
	BeaconBlockRoot   []byte `ssz-size:"32"`
	Slot              uint64
	PayloadPresent    bool
	BlobDataAvailable bool
}

// PayloadAttestationGloas is a ProgressiveContainer of three active fields.
type PayloadAttestationGloas struct {
	AggregationBits []byte                       `ssz-index:"0" ssz-size:"64"`
	Data            *PayloadAttestationDataGloas `ssz-index:"1"`
	Signature       []byte                       `ssz-index:"2" ssz-size:"96"`
}

// ExecutionRequestsGloas is a ProgressiveContainer of five lists.
type ExecutionRequestsGloas struct {
	Deposits        []*DepositRequest        `ssz-index:"0" ssz-type:"progressive-list"`
	Withdrawals     []*WithdrawalRequest     `ssz-index:"1" ssz-type:"progressive-list"`
	Consolidations  []*ConsolidationRequest  `ssz-index:"2" ssz-type:"progressive-list"`
	BuilderDeposits []*BuilderDepositRequest `ssz-index:"3" ssz-type:"progressive-list"`
	BuilderExits    []*BuilderExitRequest    `ssz-index:"4" ssz-type:"progressive-list"`
}

type BuilderDepositRequest struct {
	Pubkey                []byte `ssz-size:"48"`
	WithdrawalCredentials []byte `ssz-size:"32"`
	Amount                uint64
	Signature             []byte `ssz-size:"96"`
}

type BuilderExitRequest struct {
	SourceAddress []byte `ssz-size:"20"`
	Pubkey        []byte `ssz-size:"48"`
}
