package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/snowfork/snowbridge/relayer/relays/beacon/protocol"

	_ "github.com/mattn/go-sqlite3"
)

const BeaconStateDir = "states"
const BeaconStateFilename = "beacon_state_%d.ssz"
const BeaconStoreName = "beacon-state"

type BeaconStore interface {
	Connect() error
	Close()
	FindBeaconStateWithinRange(slot, boundary uint64) (StoredBeaconData, error)
	GetBeaconStateData(slot uint64) ([]byte, error)
	WriteEntry(attestedSlot, finalizedSlot uint64, attestedStateData, finalizedStateData []byte) error
}

type BeaconState struct {
	ID                     uint64
	AttestedSlot           uint64
	FinalizedSlot          uint64
	AttestedSyncPeriod     uint64
	FinalizedSyncPeriod    uint64
	AttestedStateFilename  string
	FinalizedStateFilename string
	Timestamp              time.Time
}

type StoredBeaconData struct {
	AttestedSlot         uint64
	FinalizedSlot        uint64
	AttestedBeaconState  []byte
	FinalizedBeaconState []byte
}

type Store struct {
	location   string
	maxEntries uint64
	db         *sql.DB
	protocol   protocol.Protocol
	mu         *sync.Mutex
}

func New(location string, maxEntries uint64, protocol protocol.Protocol) Store {
	return Store{
		location:   location,
		maxEntries: maxEntries,
		protocol:   protocol,
		mu:         &sync.Mutex{},
	}
}

func (s *Store) lock() func() {
	if s.mu == nil {
		return func() {}
	}
	s.mu.Lock()
	return s.mu.Unlock
}

func (s *Store) Connect() error {
	err := os.MkdirAll(s.location, 0755)
	if err != nil {
		return fmt.Errorf("create datastore directories: %w", err)
	}

	s.db, err = sql.Open("sqlite3", fmt.Sprintf("%s%c%s", s.location, filepath.Separator, BeaconStoreName))
	if err != nil {
		return err
	}

	err = s.createTable()
	if err != nil {
		return err
	}

	err = createBeaconStateDir(fmt.Sprintf("%s%c%s", s.location, filepath.Separator, BeaconStateDir))
	if err != nil {
		return err
	}

	return nil
}

func (s *Store) Close() {
	_ = s.db.Close()
}

// FindBeaconStateWithinRange finds a finalized and attested beacon header pair within the provided range.
func (s *Store) FindBeaconStateWithinRange(minSlot, maxSlot uint64) (StoredBeaconData, error) {
	var data StoredBeaconData

	query := `SELECT MIN(attested_slot), attested_slot, finalized_slot, attested_state_filename, finalized_state_filename FROM beacon_state WHERE finalized_slot >= ? AND finalized_slot <= ?`

	var min uint64
	var attestedSlot uint64
	var finalizedSlot uint64
	var attestedStateFilename string
	var finalizedStateFilename string
	err := s.db.QueryRow(query, minSlot, maxSlot).Scan(&min, &attestedSlot, &finalizedSlot, &attestedStateFilename, &finalizedStateFilename)
	if err != nil {
		return data, fmt.Errorf("no match found")
	}

	attestedState, err := s.ReadStateFile(attestedStateFilename)
	if err != nil {
		return data, fmt.Errorf("could not read beacon file %s", attestedStateFilename)
	}

	finalizedState, err := s.ReadStateFile(finalizedStateFilename)
	if err != nil {
		return data, fmt.Errorf("could not read beacon file %s", finalizedStateFilename)
	}

	data = StoredBeaconData{
		AttestedSlot:         attestedSlot,
		FinalizedSlot:        finalizedSlot,
		AttestedBeaconState:  attestedState,
		FinalizedBeaconState: finalizedState,
	}

	return data, nil
}

// GetBeaconStateData finds a beacon state at a slot.
func (s *Store) GetBeaconStateData(slot uint64) ([]byte, error) {
	query := `SELECT attested_slot, finalized_slot, attested_state_filename, finalized_state_filename FROM beacon_state WHERE attested_slot = ? OR finalized_slot = ? LIMIT 1`
	var attestedSlot uint64
	var finalizedSlot uint64
	var attestedStateFilename string
	var finalizedStateFilename string
	err := s.db.QueryRow(query, slot, slot).Scan(&attestedSlot, &finalizedSlot, &attestedStateFilename, &finalizedStateFilename)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// No finalized slots found within the range
			return nil, fmt.Errorf("no match found")
		}
		return nil, err
	}

	if attestedSlot == slot {
		return s.ReadStateFile(attestedStateFilename)
	}

	if finalizedSlot == slot {
		return s.ReadStateFile(finalizedStateFilename)
	}

	return nil, fmt.Errorf("no beacon state found")
}

func (s *Store) WriteEntry(attestedSlot, finalizedSlot uint64, attestedStateData, finalizedStateData []byte) error {
	unlock := s.lock()
	defer unlock()

	// Skip before writing files: storeUpdate uses INSERT OR IGNORE on finalized_slot UNIQUE,
	// so writing a different attestedSlot for an existing finalizedSlot would leak an orphan .ssz file.
	exists, err := s.hasFinalizedSlot(finalizedSlot)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}

	err = s.writeStateFile(attestedSlot, attestedStateData)
	if err != nil {
		return err
	}
	err = s.writeStateFile(finalizedSlot, finalizedStateData)
	if err != nil {
		return err
	}

	attestedSyncPeriod := s.protocol.ComputeSyncPeriodAtSlot(attestedSlot)
	finalizedSyncPeriod := s.protocol.ComputeSyncPeriodAtSlot(finalizedSlot)

	return s.storeUpdate(attestedSlot, finalizedSlot, attestedSyncPeriod, finalizedSyncPeriod)
}

func (s *Store) hasFinalizedSlot(finalizedSlot uint64) (bool, error) {
	var exists int
	err := s.db.QueryRow(`SELECT 1 FROM beacon_state WHERE finalized_slot = ? LIMIT 1`, finalizedSlot).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check existing finalized slot: %w", err)
	}
	return true, nil
}

func (s *Store) ListBeaconStates() ([]BeaconState, error) {
	var response []BeaconState

	query := `SELECT id, attested_slot, finalized_slot, attested_sync_period, finalized_sync_period, attested_state_filename, finalized_state_filename FROM beacon_state ORDER BY attested_slot`

	rows, err := s.db.Query(query)
	if err != nil {
		return response, fmt.Errorf("no match found")
	}
	defer rows.Close()

	var id uint64
	var attestedSlot uint64
	var finalizedSlot uint64
	var attestedSyncPeriod uint64
	var finalizedSyncPeriod uint64
	var attestedStateFilename string
	var finalizedStateFilename string
	for rows.Next() {
		err := rows.Scan(&id, &attestedSlot, &finalizedSlot, &attestedSyncPeriod, &finalizedSyncPeriod, &attestedStateFilename, &finalizedStateFilename)
		if err != nil {
			return response, fmt.Errorf("scan error")
		}

		response = append(response, BeaconState{
			ID:                     id,
			AttestedSlot:           attestedSlot,
			FinalizedSlot:          finalizedSlot,
			AttestedSyncPeriod:     attestedSyncPeriod,
			FinalizedSyncPeriod:    finalizedSyncPeriod,
			AttestedStateFilename:  attestedStateFilename,
			FinalizedStateFilename: finalizedStateFilename,
		})
	}

	err = rows.Err()
	if err != nil {
		return response, fmt.Errorf("row error")
	}

	return response, nil
}

// GetLatestTimestamp returns the timestamp of the most recently saved beacon state entry.
// Returns zero time if no entries exist.
func (s *Store) GetLatestTimestamp() (time.Time, error) {
	query := `SELECT timestamp FROM beacon_state ORDER BY timestamp DESC LIMIT 1`
	var timestamp int64
	err := s.db.QueryRow(query).Scan(&timestamp)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, nil
		}
		return time.Time{}, fmt.Errorf("query latest timestamp: %w", err)
	}
	return time.Unix(timestamp, 0), nil
}

func (s *Store) DeleteStateFile(filename string) error {
	err := os.Remove(s.stateFileLocation(filename))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove file: %w", err)
	}

	return nil
}

func (s *Store) ReadStateFile(filename string) ([]byte, error) {
	data, err := os.ReadFile(s.stateFileLocation(filename))
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}

	return data, nil
}

func (s *Store) StateFileExists(filename string) bool {
	_, err := os.Stat(s.stateFileLocation(filename))
	if err != nil {
		return false
	}

	return true
}

func (s *Store) PruneOldStates() ([]uint64, error) {
	unlock := s.lock()
	defer unlock()

	selectSQL := fmt.Sprintf(`
	SELECT attested_slot, finalized_slot
	FROM beacon_state
	WHERE id NOT IN (
		SELECT id FROM beacon_state
		ORDER BY attested_slot DESC, id DESC
		LIMIT %d
	)`, s.maxEntries)

	rows, err := s.db.Query(selectSQL)
	if err != nil {
		return nil, fmt.Errorf("failed to select oldest entries: %w", err)
	}

	var candidateSlots []uint64
	for rows.Next() {
		var attestedSlot, finalizedSlot uint64
		if err := rows.Scan(&attestedSlot, &finalizedSlot); err != nil {
			rows.Close()
			return nil, fmt.Errorf("failed to scan row: %w", err)
		}
		candidateSlots = append(candidateSlots, attestedSlot, finalizedSlot)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("error iterating rows: %w", err)
	}
	rows.Close()

	pruneSQL := fmt.Sprintf(`
		DELETE FROM beacon_state
		WHERE id NOT IN (
			SELECT id FROM beacon_state
			ORDER BY attested_slot DESC, id DESC
			LIMIT %d
		)`, s.maxEntries)
	if _, err := s.db.Exec(pruneSQL); err != nil {
		return nil, fmt.Errorf("failed to prune oldest entries: %w", err)
	}

	retainedFiles, err := s.retainedStateFiles()
	if err != nil {
		return nil, err
	}

	var deletedSlots []uint64
	seenDeleted := make(map[uint64]struct{}, len(candidateSlots))
	for _, slot := range candidateSlots {
		filename := fmt.Sprintf(BeaconStateFilename, slot)
		if _, keep := retainedFiles[filename]; keep {
			continue
		}
		if _, done := seenDeleted[slot]; done {
			continue
		}
		if err := s.DeleteStateFile(filename); err != nil {
			return nil, err
		}
		seenDeleted[slot] = struct{}{}
		deletedSlots = append(deletedSlots, slot)
	}

	if err := s.removeOrphanStateFiles(retainedFiles); err != nil {
		return nil, err
	}

	return deletedSlots, nil
}

func (s *Store) retainedStateFiles() (map[string]struct{}, error) {
	rows, err := s.db.Query(`SELECT attested_state_filename, finalized_state_filename FROM beacon_state`)
	if err != nil {
		return nil, fmt.Errorf("query retained state files: %w", err)
	}
	defer rows.Close()

	retained := make(map[string]struct{})
	for rows.Next() {
		var attestedFile, finalizedFile string
		if err := rows.Scan(&attestedFile, &finalizedFile); err != nil {
			return nil, fmt.Errorf("scan retained state files: %w", err)
		}
		retained[attestedFile] = struct{}{}
		retained[finalizedFile] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate retained state files: %w", err)
	}
	return retained, nil
}

func (s *Store) removeOrphanStateFiles(retained map[string]struct{}) error {
	statesDir := filepath.Join(s.location, BeaconStateDir)
	entries, err := os.ReadDir(statesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read states dir: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "beacon_state_") || !strings.HasSuffix(name, ".ssz") {
			continue
		}
		if _, keep := retained[name]; keep {
			continue
		}
		if err := s.DeleteStateFile(name); err != nil {
			return err
		}
	}
	return nil
}

func createBeaconStateDir(dirPath string) error {
	if _, err := os.Stat(dirPath); os.IsNotExist(err) {
		return os.MkdirAll(dirPath, os.ModePerm)
	}
	return nil
}

func (s *Store) createTable() error {
	sqlStmt := `CREATE TABLE IF NOT EXISTS beacon_state (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		attested_slot INTEGER NOT NULL,
		finalized_slot INTEGER NOT NULL UNIQUE,
		attested_sync_period INTEGER NOT NULL,
		finalized_sync_period INTEGER NOT NULL,
		attested_state_filename TEXT NOT NULL,
		finalized_state_filename TEXT NOT NULL,
		timestamp INTEGER DEFAULT (strftime('%s', 'now'))
	);`
	_, err := s.db.Exec(sqlStmt)
	if err != nil {
		return err
	}

	return nil
}

func (s *Store) writeStateFile(slot uint64, data []byte) error {
	err := os.WriteFile(s.stateFileLocation(fmt.Sprintf(BeaconStateFilename, slot)), data, 0644)
	if err != nil {
		return fmt.Errorf("write to file: %w", err)
	}

	return nil
}

func (s *Store) storeUpdate(attestedSlot, finalizedSlot, attestedSyncPeriod, finalizedSyncPeriod uint64) error {
	attestedStateFileName := fmt.Sprintf(BeaconStateFilename, attestedSlot)
	finalizedStateFileName := fmt.Sprintf(BeaconStateFilename, finalizedSlot)

	insertStmt := `INSERT OR IGNORE INTO beacon_state (attested_slot, finalized_slot,  attested_sync_period, finalized_sync_period, attested_state_filename, finalized_state_filename) VALUES (?, ?, ?, ?, ?, ?)`
	stmt, err := s.db.Prepare(insertStmt)
	if err != nil {
		return err
	}
	defer stmt.Close()

	_, err = stmt.Exec(attestedSlot, finalizedSlot, attestedSyncPeriod, finalizedSyncPeriod, attestedStateFileName, finalizedStateFileName)
	if err != nil {
		return err
	}

	return nil
}
func (s *Store) stateFileLocation(filename string) string {
	return fmt.Sprintf("%s%c%s%c%s", s.location, filepath.Separator, BeaconStateDir, filepath.Separator, filename)
}
