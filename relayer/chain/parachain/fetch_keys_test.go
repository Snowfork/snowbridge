package parachain

import (
	"bytes"
	"errors"
	"testing"

	"github.com/snowfork/go-substrate-rpc-client/v4/types"
)

func TestFetchKeysPaged(t *testing.T) {
	all := []types.StorageKey{
		types.NewStorageKey([]byte{0x01}),
		types.NewStorageKey([]byte{0x02}),
		types.NewStorageKey([]byte{0x03}),
		types.NewStorageKey([]byte{0x04}),
		types.NewStorageKey([]byte{0x05}),
	}
	var calls int
	got, err := fetchKeysPaged(types.NewStorageKey([]byte{0xaa}), 2, func(_ types.StorageKey, count uint32, startKey *types.StorageKey) ([]types.StorageKey, error) {
		calls++
		start := 0
		if startKey != nil {
			for i, k := range all {
				if bytes.Equal(k, *startKey) {
					start = i + 1
					break
				}
			}
		}
		end := start + int(count)
		if end > len(all) {
			end = len(all)
		}
		return all[start:end], nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 3 {
		t.Fatalf("calls=%d, want 3", calls)
	}
	if len(got) != len(all) {
		t.Fatalf("len=%d, want %d", len(got), len(all))
	}
	for i := range all {
		if !bytes.Equal(got[i], all[i]) {
			t.Fatalf("key[%d]=%x, want %x", i, got[i], all[i])
		}
	}
}

func TestFetchKeysPagedPropagatesError(t *testing.T) {
	want := errors.New("rpc error")
	_, err := fetchKeysPaged(types.NewStorageKey([]byte{0xaa}), 2, func(_ types.StorageKey, _ uint32, _ *types.StorageKey) ([]types.StorageKey, error) {
		return nil, want
	})
	if !errors.Is(err, want) {
		t.Fatalf("err=%v, want %v", err, want)
	}
}
