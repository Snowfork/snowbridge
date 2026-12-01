// Copyright 2020 Snowfork
// SPDX-License-Identifier: LGPL-3.0-only

package relaychain

import (
	"bytes"
	"testing"
)

func headData(id uint32, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(id)
	}
	return b
}

func TestSortedParaHeadsForBeefy_DropsUndersizedAndSorts(t *testing.T) {
	in := []ParaHead{
		{ParaID: 4000, Data: headData(4000, MinParaHeadLen)},
		{ParaID: 1000, Data: headData(1000, MinParaHeadLen-1)}, // dropped
		{ParaID: 2000, Data: headData(2000, MinParaHeadLen)},
	}
	out := SortedParaHeadsForBeefy(in)
	if len(out) != 2 {
		t.Fatalf("len=%d want 2", len(out))
	}
	if out[0].ParaID != 2000 || out[1].ParaID != 4000 {
		t.Fatalf("order=%v,%v", out[0].ParaID, out[1].ParaID)
	}
}

func TestSortedParaHeadsForBeefy_TruncatesToMax(t *testing.T) {
	in := make([]ParaHead, MaxParaHeads+5)
	for i := range in {
		// assign descending IDs so sort order is exercised
		id := uint32(MaxParaHeads + 5 - i)
		in[i] = ParaHead{ParaID: id, Data: headData(id, MinParaHeadLen)}
	}
	out := SortedParaHeadsForBeefy(in)
	if len(out) != MaxParaHeads {
		t.Fatalf("len=%d want %d", len(out), MaxParaHeads)
	}
	if out[0].ParaID != 1 || out[len(out)-1].ParaID != uint32(MaxParaHeads) {
		t.Fatalf("range %d..%d", out[0].ParaID, out[len(out)-1].ParaID)
	}
}

func TestSortedParaHeadsForBeefy_ReinsertsWhitelistAfterTruncate(t *testing.T) {
	in := make([]ParaHead, 0, MaxParaHeads+1)
	for id := uint32(1); id <= uint32(MaxParaHeads); id++ {
		in = append(in, ParaHead{ParaID: id, Data: headData(id, MinParaHeadLen)})
	}
	// Whitelist id is larger than MaxParaHeads so truncate would drop it.
	wl := BeefyWhitelistedParathreads[0]
	in = append(in, ParaHead{ParaID: wl, Data: headData(wl, MinParaHeadLen)})

	out := SortedParaHeadsForBeefy(in)
	found := false
	for _, h := range out {
		if h.ParaID == wl {
			found = true
			if !bytes.Equal(h.Data, headData(wl, MinParaHeadLen)) {
				t.Fatal("whitelist head data mismatch")
			}
			break
		}
	}
	if !found {
		t.Fatalf("whitelist para %d missing after truncate", wl)
	}
	if len(out) != MaxParaHeads+1 {
		t.Fatalf("len=%d want %d (max + reinsert)", len(out), MaxParaHeads+1)
	}
}

func TestSortedParaHeadsForBeefy_SkipsUndersizedWhitelist(t *testing.T) {
	wl := BeefyWhitelistedParathreads[0]
	in := []ParaHead{
		{ParaID: 1000, Data: headData(1000, MinParaHeadLen)},
		{ParaID: wl, Data: headData(wl, MinParaHeadLen-1)},
	}
	out := SortedParaHeadsForBeefy(in)
	if len(out) != 1 || out[0].ParaID != 1000 {
		t.Fatalf("got %#v", out)
	}
}
