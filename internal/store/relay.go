package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const relayConfigSettingsKey = "relay_config"

var ErrRelayTokenNotConfigured = errors.New("relay token is not configured")

// RelayConfig is the public/admin representation of relay settings.
// The secret token itself is never exposed over JSON.
type RelayConfig struct {
	Enabled  bool   `json:"enabled"`
	RelayURL string `json:"relay_url"`
	HasToken bool   `json:"has_token"`
}

type storedRelayConfig struct {
	Enabled        bool   `json:"enabled"`
	RelayURL       string `json:"relay_url"`
	TokenProtected string `json:"token_protected,omitempty"`
}

func (s *Store) loadStoredRelayConfig() (storedRelayConfig, error) {
	var raw string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, relayConfigSettingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return storedRelayConfig{}, nil
	}
	if err != nil {
		return storedRelayConfig{}, fmt.Errorf("load relay config: %w", err)
	}
	var cfg storedRelayConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return storedRelayConfig{}, fmt.Errorf("parse relay config: %w", err)
	}
	return cfg, nil
}

// GetRelayConfig returns the current relay configuration without exposing the secret token.
func (s *Store) GetRelayConfig() (RelayConfig, error) {
	stored, err := s.loadStoredRelayConfig()
	if err != nil {
		return RelayConfig{}, err
	}
	return RelayConfig{
		Enabled:  stored.Enabled,
		RelayURL: stored.RelayURL,
		HasToken: stored.TokenProtected != "",
	}, nil
}

// GetRelayToken decrypts and returns the stored relay token bytes.
// Callers must zero the returned slice after use.
func (s *Store) GetRelayToken() ([]byte, error) {
	stored, err := s.loadStoredRelayConfig()
	if err != nil {
		return nil, err
	}
	if stored.TokenProtected == "" {
		return nil, ErrRelayTokenNotConfigured
	}
	return unprotectRelayToken(stored.TokenProtected)
}

// SaveRelayConfig persists relay settings, protecting any newly provided token via DPAPI on Windows.
// If newToken is nil or empty and clearToken is false, the previously stored token is preserved.
func (s *Store) SaveRelayConfig(enabled bool, relayURL string, newToken *string, clearToken bool) (RelayConfig, error) {
	existing, err := s.loadStoredRelayConfig()
	if err != nil {
		return RelayConfig{}, err
	}

	next := storedRelayConfig{
		Enabled:        enabled,
		RelayURL:       strings.TrimRight(strings.TrimSpace(relayURL), "/"),
		TokenProtected: existing.TokenProtected,
	}

	if clearToken {
		next.TokenProtected = ""
	} else if newToken != nil && strings.TrimSpace(*newToken) != "" {
		raw := []byte(strings.TrimSpace(*newToken))
		defer clear(raw)
		prot, err := protectRelayToken(raw)
		if err != nil {
			return RelayConfig{}, fmt.Errorf("protect relay token: %w", err)
		}
		next.TokenProtected = prot
	}

	data, err := json.Marshal(next)
	if err != nil {
		return RelayConfig{}, fmt.Errorf("marshal relay config: %w", err)
	}
	_, err = s.db.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		relayConfigSettingsKey, string(data),
	)
	if err != nil {
		return RelayConfig{}, fmt.Errorf("save relay config: %w", err)
	}

	return RelayConfig{
		Enabled:  next.Enabled,
		RelayURL: next.RelayURL,
		HasToken: next.TokenProtected != "",
	}, nil
}
