package state

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return raw
}

// Platåberget block 115968. The body root comes from the node's block header.
func TestExecutionProofOfRealBlocks(t *testing.T) {
	for _, tc := range []struct {
		fixture         string
		prove           func([]byte) ([32]byte, [][32]byte, [32]byte, error)
		bodyRoot        string
		parentBlockHash string
	}{
		{"block_gloas_115968.ssz", GloasExecutionProof, "3b72fb6996412d59a20d92dde86abe3a12b94232ba62a61ac301625f1f8950f0", "9af0c93804597fe505c22f3b15abb47acb01f7c6106474b196b52f592fae0e39"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			leaf, branch, bodyRoot, err := tc.prove(readTestdata(t, tc.fixture))
			if err != nil {
				t.Fatalf("execution proof: %v", err)
			}
			if got := hex.EncodeToString(bodyRoot[:]); got != tc.bodyRoot {
				t.Fatalf("body root mismatch\n got  %s\n want %s", got, tc.bodyRoot)
			}
			if got := hex.EncodeToString(leaf[:]); got != tc.parentBlockHash {
				t.Fatalf("leaf mismatch\n got  %s\n want %s", got, tc.parentBlockHash)
			}
			if !verifyProof(t, leaf, branch, GloasExecutionCommitmentGindex, bodyRoot) {
				t.Fatal("branch does not verify against the body root")
			}
			leaf[0] ^= 1
			if verifyProof(t, leaf, branch, GloasExecutionCommitmentGindex, bodyRoot) {
				t.Fatal("an altered parent_block_hash still verified")
			}
		})
	}
}

// ssz_random vector case_0 of the consensus-specs v1.7.4 mainnet tests. Every operation list in it
// has entries, including the ones the real block lacks.
func TestBodyRootMatchesSpecVectors(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		body    any
		root    string
	}{
		{"body_gloas_vector.ssz", &BeaconBlockBodyGloas{}, "1d9d2624034c4bd5c0dea7595edff0e5e7cc6e3bcf13ef0b8776cc3499b807f2"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			if err := gloasSSZ.UnmarshalSSZ(tc.body, readTestdata(t, tc.fixture)); err != nil {
				t.Fatalf("decode: %v", err)
			}
			root, err := gloasSSZ.HashTreeRoot(tc.body)
			if err != nil {
				t.Fatalf("hash tree root: %v", err)
			}
			if got := hex.EncodeToString(root[:]); got != tc.root {
				t.Fatalf("root mismatch\n got  %s\n want %s", got, tc.root)
			}
		})
	}
}
