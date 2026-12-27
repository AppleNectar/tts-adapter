package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var ErrInvalidAudioPath = errors.New("invalid audio path")

type Store struct {
	db       *sql.DB
	dataDir  string
	audioDir string
}

// Open initializes the data directory, SQLite database, and schema.
func Open(dataDir string) (*Store, error) {
	audioDir := filepath.Join(dataDir, "audio")
	if err := os.MkdirAll(audioDir, 0o755); err != nil {
		return nil, fmt.Errorf("create audio dir: %w", err)
	}

	dbPath := filepath.Join(dataDir, "app.db")
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)", filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite works best with a single writer connection in WAL mode for simplicity.
	db.SetMaxOpenConns(1)

	s := &Store{
		db:       db,
		dataDir:  dataDir,
		audioDir: audioDir,
	}

	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.recoverStaleJobs(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := s.EnsureInitialE2EEKey(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) AudioDir() string {
	return s.audioDir
}

// SafeResolveAudioPath resolves relPath under audioDir and rejects directory traversal.
func (s *Store) SafeResolveAudioPath(relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", ErrInvalidAudioPath
	}
	baseAbs, err := filepath.Abs(s.audioDir)
	if err != nil {
		return "", err
	}
	targetAbs, err := filepath.Abs(filepath.Join(baseAbs, filepath.FromSlash(relPath)))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(baseAbs, targetAbs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", ErrInvalidAudioPath
	}
	return targetAbs, nil
}

func (s *Store) ResolveAudioPath(relPath string) string {
	p, err := s.SafeResolveAudioPath(relPath)
	if err != nil {
		return ""
	}
	return p
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS api_keys (
	id           TEXT PRIMARY KEY,
	name         TEXT NOT NULL,
	key_prefix   TEXT NOT NULL,
	key_hash     TEXT NOT NULL UNIQUE,
	created_at   TEXT NOT NULL,
	last_used_at TEXT,
	revoked_at   TEXT
);

CREATE TABLE IF NOT EXISTS jobs (
	id             TEXT PRIMARY KEY,
	api_key_id     TEXT REFERENCES api_keys(id) ON DELETE SET NULL,
	source_label   TEXT NOT NULL DEFAULT '',
	text           TEXT NOT NULL,
	model          TEXT NOT NULL,
	voice          TEXT NOT NULL,
	auto_play      INTEGER NOT NULL DEFAULT 1,
	status         TEXT NOT NULL,
	audio_path     TEXT NOT NULL DEFAULT '',
	duration_ms    INTEGER NOT NULL DEFAULT 0,
	error_message  TEXT NOT NULL DEFAULT '',
	created_at     TEXT NOT NULL,
	synthesized_at TEXT,
	played_at      TEXT
);

CREATE INDEX IF NOT EXISTS idx_jobs_created_at ON jobs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_jobs_status ON jobs(status);

CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS e2ee_keys (
	kid          TEXT PRIMARY KEY,
	label        TEXT NOT NULL DEFAULT '',
	public_key   TEXT NOT NULL,
	private_key  TEXT NOT NULL,
	status       TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	last_used_at TEXT,
	revoked_at   TEXT
);

CREATE INDEX IF NOT EXISTS idx_e2ee_keys_status ON e2ee_keys(status);

CREATE TABLE IF NOT EXISTS e2ee_nonces (
	msg_id     TEXT PRIMARY KEY,
	expires_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_e2ee_nonces_expires_at ON e2ee_nonces(expires_at);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}
	return nil
}

// recoverStaleJobs fixes jobs interrupted by an abrupt shutdown.
func (s *Store) recoverStaleJobs() error {
	_, err := s.db.Exec(`
		UPDATE jobs
		SET status = 'failed', error_message = 'interrupted by server restart'
		WHERE status IN ('queued', 'synthesizing')
	`)
	if err != nil {
		return fmt.Errorf("recover synthesizing jobs: %w", err)
	}
	_, err = s.db.Exec(`
		UPDATE jobs
		SET status = 'ready'
		WHERE status = 'playing'
	`)
	if err != nil {
		return fmt.Errorf("recover playing jobs: %w", err)
	}
	return nil
}

// NewID generates a lexicographically sortable unique ID (UTC timestamp + random hex).
func NewID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102T150405.000000"), hex.EncodeToString(b[:]))
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
