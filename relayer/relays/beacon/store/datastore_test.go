package store

import (
	"fmt"
	"os"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/snowfork/snowbridge/relayer/relays/beacon/config"
	"github.com/snowfork/snowbridge/relayer/relays/beacon/protocol"
	"github.com/snowfork/snowbridge/relayer/relays/testutil"
	"github.com/stretchr/testify/require"
)

const TestDataStoreFile = "./"
const MaxRedundancy = 20

func TestGetBeaconState(t *testing.T) {
	_ = os.RemoveAll(TestDataStoreFile + BeaconStateDir)
	_ = os.Remove(TestDataStoreFile + BeaconStoreName)

	specSettings := config.SpecSettings{
		SlotsInEpoch:                 32,
		EpochsPerSyncCommitteePeriod: 256,
		ForkVersions: config.ForkVersions{
			Deneb:   0,
			Electra: 800000,
		},
	}
	store := New(TestDataStoreFile, 100, *protocol.New(specSettings, MaxRedundancy))

	err := store.Connect()
	require.NoError(t, err)
	defer func() {
		err := os.RemoveAll(TestDataStoreFile + BeaconStateDir)
		require.NoError(t, err)
		err = os.Remove(TestDataStoreFile + BeaconStoreName)
		require.NoError(t, err)
		store.Close()
	}()

	attestedSlot := uint64(4570816)
	finalizedSlot := uint64(4570752)

	attestedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", attestedSlot))
	require.NoError(t, err)
	finalizedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", finalizedSlot))
	require.NoError(t, err)

	err = store.WriteEntry(attestedSlot, finalizedSlot, attestedState, finalizedState)
	require.NoError(t, err)

	// Check that we can get the beacon states
	attestedStateStore, err := store.GetBeaconStateData(attestedSlot)
	require.NoError(t, err)
	require.Equal(t, attestedState, attestedStateStore)

	finalizedStateStore, err := store.GetBeaconStateData(finalizedSlot)
	require.NoError(t, err)
	require.Equal(t, finalizedState, finalizedStateStore)

	// Check that a non-existent state returns an error
	_, err = store.GetBeaconStateData(35345345)
	require.Error(t, err)
}

func TestPruneOldStates(t *testing.T) {
	_ = os.RemoveAll(TestDataStoreFile + BeaconStateDir)
	_ = os.Remove(TestDataStoreFile + BeaconStoreName)

	store := New(TestDataStoreFile, 2, *protocol.New(config.SpecSettings{
		SlotsInEpoch:                 32,
		EpochsPerSyncCommitteePeriod: 256,
		ForkVersions: config.ForkVersions{
			Deneb:   0,
			Electra: 800000,
		},
	}, MaxRedundancy))
	err := store.Connect()
	require.NoError(t, err)
	defer func() {
		err := os.RemoveAll(TestDataStoreFile + BeaconStateDir)
		require.NoError(t, err)
		err = os.Remove(TestDataStoreFile + BeaconStoreName)
		require.NoError(t, err)
		store.Close()
	}()

	// entry 1
	pair1FinalizedSlot := uint64(4570816)
	pair1AttestedSlot := uint64(4570752)

	pair1AttestedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair1AttestedSlot))
	require.NoError(t, err)
	pair1FinalizedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair1FinalizedSlot))
	require.NoError(t, err)

	err = store.WriteEntry(pair1AttestedSlot, pair1FinalizedSlot, pair1AttestedState, pair1FinalizedState)
	require.NoError(t, err)

	// entry 2
	pair2FinalizedSlot := uint64(4571072)
	pair2AttestedSlot := uint64(4571136)

	pair2AttestedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair2AttestedSlot))
	require.NoError(t, err)
	pair2FinalizedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair2FinalizedSlot))
	require.NoError(t, err)

	err = store.WriteEntry(pair2AttestedSlot, pair2FinalizedSlot, pair2AttestedState, pair2FinalizedState)
	require.NoError(t, err)

	// entry 3
	pair3FinalizedSlot := uint64(4644864)
	pair3AttestedSlot := uint64(4644928)

	pair3AttestedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair3AttestedSlot))
	require.NoError(t, err)
	pair3FinalizedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair3FinalizedSlot))
	require.NoError(t, err)

	err = store.WriteEntry(pair3AttestedSlot, pair3FinalizedSlot, pair3AttestedState, pair3FinalizedState)
	require.NoError(t, err)

	_, err = store.GetBeaconStateData(pair1FinalizedSlot)
	require.NoError(t, err)
	_, err = store.GetBeaconStateData(pair1AttestedSlot)
	require.NoError(t, err)

	deleted, err := store.PruneOldStates()
	require.NoError(t, err)
	require.Equal(t, []uint64{pair1AttestedSlot, pair1FinalizedSlot}, deleted) // Check the oldest slots were deleted

	// Check the files were also deleted
	_, err = store.GetBeaconStateData(pair1FinalizedSlot)
	require.Error(t, err)
	_, err = store.GetBeaconStateData(pair1AttestedSlot)
	require.Error(t, err)
}

func TestFindBeaconStateWithinRange(t *testing.T) {
	_ = os.RemoveAll(TestDataStoreFile + BeaconStateDir)
	_ = os.Remove(TestDataStoreFile + BeaconStoreName)

	p := protocol.New(config.SpecSettings{
		SlotsInEpoch:                 32,
		EpochsPerSyncCommitteePeriod: 256,
		ForkVersions: config.ForkVersions{
			Deneb:   0,
			Electra: 800000,
		},
	}, MaxRedundancy)
	store := New(TestDataStoreFile, 2, *p)
	err := store.Connect()
	require.NoError(t, err)
	defer func() {
		err := os.RemoveAll(TestDataStoreFile + BeaconStateDir)
		require.NoError(t, err)
		err = os.Remove(TestDataStoreFile + BeaconStoreName)
		require.NoError(t, err)
		store.Close()
	}()

	// entry 1
	pair1FinalizedSlot := uint64(4570816)
	pair1AttestedSlot := uint64(4570752)

	pair1AttestedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair1AttestedSlot))
	require.NoError(t, err)
	pair1FinalizedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair1FinalizedSlot))
	require.NoError(t, err)

	err = store.WriteEntry(pair1AttestedSlot, pair1FinalizedSlot, pair1AttestedState, pair1FinalizedState)
	require.NoError(t, err)

	// entry 2
	pair2FinalizedSlot := uint64(4571072)
	pair2AttestedSlot := uint64(4571136)

	pair2AttestedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair2AttestedSlot))
	require.NoError(t, err)
	pair2FinalizedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair2FinalizedSlot))
	require.NoError(t, err)

	err = store.WriteEntry(pair2AttestedSlot, pair2FinalizedSlot, pair2AttestedState, pair2FinalizedState)
	require.NoError(t, err)

	// entry 3
	pair3FinalizedSlot := uint64(4644864)
	pair3AttestedSlot := uint64(4644928)

	pair3AttestedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair3AttestedSlot))
	require.NoError(t, err)
	pair3FinalizedState, err := testutil.LoadFile(fmt.Sprintf("%d.ssz", pair3FinalizedSlot))
	require.NoError(t, err)

	err = store.WriteEntry(pair3AttestedSlot, pair3FinalizedSlot, pair3AttestedState, pair3FinalizedState)
	require.NoError(t, err)

	period568Start := uint64(568 * 256 * 32)
	beaconData, err := store.FindBeaconStateWithinRange(4644864, period568Start)
	require.NoError(t, err)

	require.Equal(t, pair3AttestedSlot, beaconData.AttestedSlot)
	require.Equal(t, pair3FinalizedSlot, beaconData.FinalizedSlot)

	period558Start := uint64(558 * 256 * 32)
	beaconData, err = store.FindBeaconStateWithinRange(4570003, period558Start)
	require.NoError(t, err)

	require.Equal(t, pair1AttestedSlot, beaconData.AttestedSlot)
	require.Equal(t, pair1FinalizedSlot, beaconData.FinalizedSlot)

	period559Start := uint64(559 * 256 * 32)
	beaconData, err = store.FindBeaconStateWithinRange(4570800, period559Start)
	require.NoError(t, err)

	require.Equal(t, int(pair1AttestedSlot), int(beaconData.AttestedSlot))
	require.Equal(t, int(pair1FinalizedSlot), int(beaconData.FinalizedSlot))
}

func newTempTestStore(t *testing.T, maxEntries uint64) Store {
	t.Helper()
	p := protocol.New(config.SpecSettings{
		SlotsInEpoch:                 32,
		EpochsPerSyncCommitteePeriod: 256,
		ForkVersions:                 config.ForkVersions{Deneb: 0, Electra: 800000},
	}, MaxRedundancy)
	s := New(t.TempDir(), maxEntries, *p)
	require.NoError(t, s.Connect())
	t.Cleanup(func() { s.Close() })
	return s
}

func TestWriteEntrySkipsDuplicateFinalizedSlotWithoutOrphanFile(t *testing.T) {
	s := newTempTestStore(t, 10)

	require.NoError(t, s.WriteEntry(1064, 1000, []byte("att-1"), []byte("fin-1")))
	// Periodic saver writes a different attested slot for the same finalized slot.
	require.NoError(t, s.WriteEntry(1073, 1000, []byte("att-dup"), []byte("fin-1")))

	require.True(t, s.StateFileExists(fmt.Sprintf(BeaconStateFilename, 1064)))
	require.True(t, s.StateFileExists(fmt.Sprintf(BeaconStateFilename, 1000)))
	require.False(t, s.StateFileExists(fmt.Sprintf(BeaconStateFilename, 1073)),
		"duplicate finalized_slot must not leave an unreferenced attested state file on disk")
}

func TestPruneOldStatesPreservesSharedFilesAndRemovesOrphans(t *testing.T) {
	s := newTempTestStore(t, 2)

	// Overlapping epochs: row 1 attested (1064) == row 3 finalized (1064).
	require.NoError(t, s.WriteEntry(1064, 1000, []byte("s1064"), []byte("s1000")))
	require.NoError(t, s.WriteEntry(1096, 1032, []byte("s1096"), []byte("s1032")))
	require.NoError(t, s.WriteEntry(1128, 1064, []byte("s1128"), []byte("s1064")))

	// Plant a pre-existing orphan file on disk.
	orphan := fmt.Sprintf(BeaconStateFilename, 999999)
	require.NoError(t, os.WriteFile(s.stateFileLocation(orphan), []byte("orphan"), 0644))

	deleted, err := s.PruneOldStates()
	require.NoError(t, err)
	require.Equal(t, []uint64{1000}, deleted)

	// Shared slot 1064 must stay readable for retained row 3; unreferenced 1000 and orphan must be gone.
	require.False(t, s.StateFileExists(fmt.Sprintf(BeaconStateFilename, 1000)))
	require.False(t, s.StateFileExists(orphan))
	data, err := s.GetBeaconStateData(1064)
	require.NoError(t, err)
	require.Equal(t, []byte("s1064"), data)
}

func TestPruneOldStatesUsesAttestedSlotOrderConsistently(t *testing.T) {
	s := newTempTestStore(t, 2)

	// Insert higher attested slot earlier, then an older attested slot later (newer timestamp).
	require.NoError(t, s.WriteEntry(2064, 2000, []byte("s2064"), []byte("s2000")))
	require.NoError(t, s.WriteEntry(2128, 2064, []byte("s2128"), []byte("s2064")))
	_, err := s.db.Exec(`UPDATE beacon_state SET timestamp = 100 WHERE finalized_slot IN (2000, 2064)`)
	require.NoError(t, err)
	require.NoError(t, s.WriteEntry(1064, 1000, []byte("s1064"), []byte("s1000")))
	_, err = s.db.Exec(`UPDATE beacon_state SET timestamp = 200 WHERE finalized_slot = 1000`)
	require.NoError(t, err)

	deleted, err := s.PruneOldStates()
	require.NoError(t, err)
	require.Equal(t, []uint64{1064, 1000}, deleted)

	rows, err := s.ListBeaconStates()
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, uint64(2064), rows[0].AttestedSlot)
	require.Equal(t, uint64(2128), rows[1].AttestedSlot)
	require.True(t, s.StateFileExists(fmt.Sprintf(BeaconStateFilename, 2000)))
	require.True(t, s.StateFileExists(fmt.Sprintf(BeaconStateFilename, 2064)))
	require.True(t, s.StateFileExists(fmt.Sprintf(BeaconStateFilename, 2128)))
}
