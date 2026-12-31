package executionV3

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/snowfork/go-substrate-rpc-client/v4/types"
	"github.com/stretchr/testify/require"

	"github.com/snowfork/snowbridge/relayer/chain/parachain"
	contractsv1 "github.com/snowfork/snowbridge/relayer/contracts/v1"
)

func encodeV1SendTokenPayload(t *testing.T, variant types.U8, dest any) []byte {
	t.Helper()
	destBytes, err := types.EncodeToBytes(dest)
	require.NoError(t, err)
	cmdBytes, err := types.EncodeToBytes(parachain.SendToken{
		Destination: parachain.Destination{
			Variant:          variant,
			DestinationBytes: destBytes,
		},
	})
	require.NoError(t, err)
	payload, err := types.EncodeToBytes(parachain.InboundMessage{
		Version:      0,
		ChainID:      1,
		Command:      1,
		CommandBytes: cmdBytes,
	})
	require.NoError(t, err)
	return payload
}

func TestV1DestinationAddressEmptyPayload(t *testing.T) {
	r := NewRelay(&Config{}, nil)
	r.config.Sink.SS58Prefix = 0

	_, err := r.v1DestinationAddress(&contractsv1.GatewayOutboundMessageAccepted{Payload: nil})
	require.Error(t, err)

	_, err = r.v1DestinationAddress(&contractsv1.GatewayOutboundMessageAccepted{Payload: []byte{}})
	require.Error(t, err)
}

func TestV1DestinationAddressVariants(t *testing.T) {
	r := NewRelay(&Config{}, nil)
	r.config.Sink.SS58Prefix = 0

	acct32 := types.NewH256(make([]byte, 32))
	acct32[0] = 0x11
	acct32[31] = 0x22
	wantSS58, err := parachain.SS58Encode(acct32.Hex(), 0)
	require.NoError(t, err)

	// Variant 0: Account32 -> SS58
	got, err := r.v1DestinationAddress(&contractsv1.GatewayOutboundMessageAccepted{
		Payload: encodeV1SendTokenPayload(t, 0, acct32),
	})
	require.NoError(t, err)
	require.Equal(t, wantSS58, got)

	// Variant 1: ForeignAccountId32 -> SS58
	got, err = r.v1DestinationAddress(&contractsv1.GatewayOutboundMessageAccepted{
		Payload: encodeV1SendTokenPayload(t, 1, parachain.ForeignAccountId32{
			ParaID: 2034,
			ID:     acct32,
			Fee:    types.NewU128(*big.NewInt(0)),
		}),
	})
	require.NoError(t, err)
	require.Equal(t, wantSS58, got)

	// Variant 2: ForeignAccountId20 (e.g. Mythos) -> raw 0x EVM address
	acct20Hex := "0x7ef85494c50e64d8c3866c82d7eb91cbb9eaa8ec"
	acct20 := types.NewH160(common.HexToAddress(acct20Hex).Bytes())
	got, err = r.v1DestinationAddress(&contractsv1.GatewayOutboundMessageAccepted{
		Payload: encodeV1SendTokenPayload(t, 2, parachain.ForeignAccountId20{
			ParaID: 3369,
			ID:     acct20,
			Fee:    types.NewU128(*big.NewInt(0)),
		}),
	})
	require.NoError(t, err)
	require.Equal(t, acct20Hex, got)

	// Command 0 (RegisterToken) -> empty destination
	regPayload, err := types.EncodeToBytes(parachain.InboundMessage{Version: 0, ChainID: 1, Command: 0})
	require.NoError(t, err)
	got, err = r.v1DestinationAddress(&contractsv1.GatewayOutboundMessageAccepted{Payload: regPayload})
	require.NoError(t, err)
	require.Empty(t, got)
}
