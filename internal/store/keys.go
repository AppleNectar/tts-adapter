package store

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

var ErrInvalidAPIKey = errors.New("invalid or revoked api key")

type APIKey struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	KeyPrefix  string  `json:"key_prefix"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at,omitempty"`
	RevokedAt  *string `json:"revoked_at,omitempty"`
}

type CreatedAPIKey struct {
	APIKey
	PlainKey string `json:"plain_key"`
}

func hashKey(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// CreateAPIKey generates a new random API key, stores only its SHA-256 hash,
// and returns the plaintext key once.
func (s *Store) CreateAPIKey(name string) (*CreatedAPIKey, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Unnamed Key"
	}

	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("generate random key: %w", err)
	}
	plain := "ttsa_" + base64.RawURLEncoding.EncodeToString(raw[:])
	prefix := plain[:12] + "..."
	keyHash := hashKey(plain)

	id := NewID()
	createdAt := nowRFC3339()

	_, err := s.db.Exec(
		`INSERT INTO api_keys (id, name, key_prefix, key_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
		id, name, prefix, keyHash, createdAt,
	)
	if err != nil {
		return nil, fmt.Errorf("insert api key: %w", err)
	}

	return &CreatedAPIKey{
		APIKey: APIKey{
			ID:        id,
			Name:      name,
			KeyPrefix: prefix,
			CreatedAt: createdAt,
		},
		PlainKey: plain,
	}, nil
}

// ValidateAPIKey checks the plaintext key against active keys and updates last_used_at.
func (s *Store) ValidateAPIKey(plain string) (*APIKey, error) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return nil, ErrInvalidAPIKey
	}
	targetHash := hashKey(plain)

	var k APIKey
	var storedHash string
	var lastUsed, revoked sql.NullString

	err := s.db.QueryRow(
		`SELECT id, name, key_prefix, key_hash, created_at, last_used_at, revoked_at
		 FROM api_keys WHERE key_hash = ?`,
		targetHash,
	).Scan(&k.ID, &k.Name, &k.KeyPrefix, &storedHash, &k.CreatedAt, &lastUsed, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidAPIKey
	}
	if err != nil {
		return nil, fmt.Errorf("query api key: %w", err)
	}

	if subtle.ConstantTimeCompare([]byte(targetHash), []byte(storedHash)) != 1 {
		return nil, ErrInvalidAPIKey
	}
	if revoked.Valid && revoked.String != "" {
		return nil, ErrInvalidAPIKey
	}

	now := nowRFC3339()
	_, _ = s.db.Exec(`UPDATE api_keys SET last_used_at = ? WHERE id = ?`, now, k.ID)
	k.LastUsedAt = &now
	return &k, nil
}

// ListAPIKeys returns all API keys ordered by creation time descending.
func (s *Store) ListAPIKeys() ([]APIKey, error) {
	rows, err := s.db.Query(
		`SELECT id, name, key_prefix, created_at, last_used_at, revoked_at
		 FROM api_keys ORDER BY created_at DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()

	keys := make([]APIKey, 0)
	for rows.Next() {
		var k APIKey
		var lastUsed, revoked sql.NullString
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.CreatedAt, &lastUsed, &revoked); err != nil {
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

// RevokeAPIKey marks an API key as revoked.
func (s *Store) RevokeAPIKey(id string) error {
	res, err := s.db.Exec(
		`UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		nowRFC3339(), id,
	)
	if err != nil {
		return fmt.Errorf("revoke api key: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteAPIKey permanently deletes an API key record.
func (s *Store) DeleteAPIKey(id string) error {
	res, err := s.db.Exec(`DELETE FROM api_keys WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete api key: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListActiveAPIKeyHashes returns the SHA-256 hex hashes of all non-revoked API keys (up to 256).
// Plaintext keys are never stored or returned.
func (s *Store) ListActiveAPIKeyHashes() ([]string, error) {
	rows, err := s.db.Query(
		`SELECT key_hash FROM api_keys WHERE revoked_at IS NULL ORDER BY created_at DESC LIMIT 256`,
	)
	if err != nil {
		return nil, fmt.Errorf("list active api key hashes: %w", err)
	}
	defer rows.Close()

	hashes := make([]string, 0)
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		hashes = append(hashes, h)
	}
	return hashes, rows.Err()
}
