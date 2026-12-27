package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"tts-adapter/internal/e2ee"
)

const (
	E2EEKeyStatusActive      = "active"
	E2EEKeyStatusDecryptOnly = "decrypt_only"
	E2EEKeyStatusRevoked     = "revoked"
)

var (
	ErrE2EEKeyNotFound = errors.New("encryption key not found")
	ErrE2EEKeyRevoked  = errors.New("encryption key is revoked")
	ErrE2EEKeyNotRevoked = errors.New("only revoked encryption keys can be deleted")
)

// E2EEKey represents the public metadata of an E2EE X25519 key pair.
// Private key bytes are never exposed in this struct.
type E2EEKey struct {
	KeyID      string  `json:"kid"`
	Label      string  `json:"label"`
	PublicKey  string  `json:"public_key"`
	Status     string  `json:"status"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at,omitempty"`
	RevokedAt  *string `json:"revoked_at,omitempty"`
}

// EnsureInitialE2EEKey creates a default active E2EE key pair on first run (when no keys exist yet).
func (s *Store) EnsureInitialE2EEKey() (*E2EEKey, error) {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM e2ee_keys`).Scan(&count); err != nil {
		return nil, fmt.Errorf("count e2ee keys: %w", err)
	}
	if count > 0 {
		return nil, nil
	}
	return s.RotateE2EEKey("Default E2EE Key")
}

// RotateE2EEKey generates a new active X25519 key pair and demotes any previous active keys to decrypt_only.
func (s *Store) RotateE2EEKey(label string) (*E2EEKey, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "E2EE Key"
	}
	if runes := []rune(label); len(runes) > 100 {
		label = string(runes[:100])
	}

	kp, err := e2ee.GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	protectedPriv, err := e2ee.ProtectPrivateKey(kp.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("protect e2ee private key: %w", err)
	}
	// Clear raw private key bytes after protection.
	for i := range kp.PrivateKey {
		kp.PrivateKey[i] = 0
	}

	createdAt := nowRFC3339()

	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin rotate e2ee key: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(
		`UPDATE e2ee_keys SET status = ? WHERE status = ?`,
		E2EEKeyStatusDecryptOnly, E2EEKeyStatusActive,
	); err != nil {
		return nil, fmt.Errorf("demote active e2ee keys: %w", err)
	}

	if _, err := tx.Exec(
		`INSERT INTO e2ee_keys (kid, label, public_key, private_key, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		kp.KeyID, label, kp.PublicKey, protectedPriv, E2EEKeyStatusActive, createdAt,
	); err != nil {
		return nil, fmt.Errorf("insert e2ee key: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit rotate e2ee key: %w", err)
	}

	return &E2EEKey{
		KeyID:     kp.KeyID,
		Label:     label,
		PublicKey: kp.PublicKey,
		Status:    E2EEKeyStatusActive,
		CreatedAt: createdAt,
	}, nil
}

// ListE2EEKeys lists all E2EE keys (active first, then decrypt_only, then revoked).
func (s *Store) ListE2EEKeys() ([]E2EEKey, error) {
	rows, err := s.db.Query(`
		SELECT kid, label, public_key, status, created_at, last_used_at, revoked_at
		FROM e2ee_keys
		ORDER BY
			CASE status
				WHEN 'active' THEN 0
				WHEN 'decrypt_only' THEN 1
				ELSE 2
			END,
			created_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("list e2ee keys: %w", err)
	}
	defer rows.Close()

	keys := make([]E2EEKey, 0)
	for rows.Next() {
		var k E2EEKey
		var lastUsed, revoked sql.NullString
		if err := rows.Scan(&k.KeyID, &k.Label, &k.PublicKey, &k.Status, &k.CreatedAt, &lastUsed, &revoked); err != nil {
			return nil, err
		}
		if lastUsed.Valid {
			v := lastUsed.String
			k.LastUsedAt = &v
		}
		if revoked.Valid {
			v := revoked.String
			k.RevokedAt = &v
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// GetE2EEPrivateKey retrieves and unprotects the raw 32-byte private key for an active or decrypt_only kid.
func (s *Store) GetE2EEPrivateKey(kid string) ([]byte, error) {
	var storedPriv, status string
	err := s.db.QueryRow(
		`SELECT private_key, status FROM e2ee_keys WHERE kid = ?`,
		kid,
	).Scan(&storedPriv, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrE2EEKeyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("query e2ee key: %w", err)
	}
	if status != E2EEKeyStatusActive && status != E2EEKeyStatusDecryptOnly {
		return nil, ErrE2EEKeyRevoked
	}
	raw, err := e2ee.UnprotectPrivateKey(storedPriv)
	if err != nil {
		return nil, fmt.Errorf("unprotect e2ee private key: %w", err)
	}
	if len(raw) != e2ee.PrivateKeySize {
		clear(raw)
		return nil, e2ee.ErrInvalidPrivateKey
	}
	return raw, nil
}

// TouchE2EEKey updates last_used_at for the given key ID.
func (s *Store) TouchE2EEKey(kid string) {
	_, _ = s.db.Exec(`UPDATE e2ee_keys SET last_used_at = ? WHERE kid = ?`, nowRFC3339(), kid)
}

// RevokeE2EEKey marks an E2EE key as revoked and wipes its stored private key material.
func (s *Store) RevokeE2EEKey(kid string) error {
	res, err := s.db.Exec(
		`UPDATE e2ee_keys SET status = ?, private_key = '', revoked_at = ?
		 WHERE kid = ? AND status != ?`,
		E2EEKeyStatusRevoked, nowRFC3339(), kid, E2EEKeyStatusRevoked,
	)
	if err != nil {
		return fmt.Errorf("revoke e2ee key: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteE2EEKey removes a revoked E2EE key record from the database.
func (s *Store) DeleteE2EEKey(kid string) error {
	var status string
	err := s.db.QueryRow(`SELECT status FROM e2ee_keys WHERE kid = ?`, kid).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	}
	if err != nil {
		return fmt.Errorf("query e2ee key status: %w", err)
	}
	if status != E2EEKeyStatusRevoked {
		return ErrE2EEKeyNotRevoked
	}
	if _, err := s.db.Exec(`DELETE FROM e2ee_keys WHERE kid = ?`, kid); err != nil {
		return fmt.Errorf("delete e2ee key: %w", err)
	}
	return nil
}

// RecordE2EENonce atomically records msgID for replay protection and prunes expired entries.
// Returns true if msgID is fresh, or false if it was already seen within the retention window.
func (s *Store) RecordE2EENonce(msgID string, now time.Time, ttl time.Duration) (bool, error) {
	nowUnix := now.Unix()
	expiresAt := now.Add(ttl).Unix()

	if _, err := s.db.Exec(`DELETE FROM e2ee_nonces WHERE expires_at <= ?`, nowUnix); err != nil {
		return false, fmt.Errorf("prune expired nonces: %w", err)
	}
	res, err := s.db.Exec(
		`INSERT OR IGNORE INTO e2ee_nonces (msg_id, expires_at) VALUES (?, ?)`,
		msgID, expiresAt,
	)
	if err != nil {
		return false, fmt.Errorf("record nonce: %w", err)
	}
	affected, _ := res.RowsAffected()
	return affected > 0, nil
}
