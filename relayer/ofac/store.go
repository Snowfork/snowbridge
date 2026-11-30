package ofac

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

const (
	metaCooldownUntil = "cooldown_until"
)

type store struct {
	db *sql.DB
}

func openStore(path string) (*store, error) {
	if path == "" {
		return nil, fmt.Errorf("empty ofac cache path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create ofac cache dir: %w", err)
	}
	// WAL + busy timeout so parachain and ethereum fastpaths can share one file.
	dsn := fmt.Sprintf("file:%s?_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate", path)
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(0)
	s := &store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS ofac_cache (
	address TEXT PRIMARY KEY NOT NULL,
	banned INTEGER NOT NULL,
	expires_at INTEGER
);
CREATE TABLE IF NOT EXISTS ofac_meta (
	key TEXT PRIMARY KEY NOT NULL,
	value TEXT NOT NULL
);
`)
	return err
}

func (s *store) close() {
	if s == nil || s.db == nil {
		return
	}
	_ = s.db.Close()
}

func (s *store) getMany(addrs []string, now time.Time) (map[string]cacheEntry, error) {
	out := make(map[string]cacheEntry, len(addrs))
	if s == nil || len(addrs) == 0 {
		return out, nil
	}
	nowUnix := now.Unix()
	for _, addr := range addrs {
		var bannedInt int
		var expires sql.NullInt64
		err := s.db.QueryRow(
			`SELECT banned, expires_at FROM ofac_cache WHERE address = ?`,
			addr,
		).Scan(&bannedInt, &expires)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		entry := cacheEntry{banned: bannedInt != 0}
		if expires.Valid {
			if expires.Int64 <= nowUnix {
				continue
			}
			entry.expiresAt = time.Unix(expires.Int64, 0).UTC()
		}
		out[addr] = entry
	}
	return out, nil
}

func (s *store) putMany(entries map[string]cacheEntry) error {
	if s == nil || len(entries) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`
INSERT INTO ofac_cache(address, banned, expires_at) VALUES(?, ?, ?)
ON CONFLICT(address) DO UPDATE SET
	banned = excluded.banned,
	expires_at = excluded.expires_at
`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for addr, entry := range entries {
		var expires any
		if !entry.expiresAt.IsZero() {
			expires = entry.expiresAt.Unix()
		}
		banned := 0
		if entry.banned {
			banned = 1
		}
		if _, err := stmt.Exec(addr, banned, expires); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *store) getCooldownUntil() (time.Time, error) {
	if s == nil {
		return time.Time{}, nil
	}
	var value string
	err := s.db.QueryRow(
		`SELECT value FROM ofac_meta WHERE key = ?`,
		metaCooldownUntil,
	).Scan(&value)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	until, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, err
	}
	return until.UTC(), nil
}

func (s *store) setCooldownUntil(until time.Time) error {
	if s == nil {
		return nil
	}
	if until.IsZero() {
		_, err := s.db.Exec(`DELETE FROM ofac_meta WHERE key = ?`, metaCooldownUntil)
		return err
	}
	_, err := s.db.Exec(`
INSERT INTO ofac_meta(key, value) VALUES(?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value
`, metaCooldownUntil, until.UTC().Format(time.RFC3339))
	return err
}
