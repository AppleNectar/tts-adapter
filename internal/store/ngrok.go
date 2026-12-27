package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const ngrokConfigSettingsKey = "ngrok_config"

var ErrNgrokTokenNotConfigured = errors.New("ngrok authtoken is not configured")

// NgrokConfig is the public/admin representation of embedded ngrok settings.
// The secret authtoken itself is never exposed over JSON.
type NgrokConfig struct {
	Enabled  bool   `json:"enabled"`
	Domain   string `json:"domain"`
	HasToken bool   `json:"has_token"`
}

type storedNgrokConfig struct {
	Enabled        bool   `json:"enabled"`
	Domain         string `json:"domain"`
	TokenProtected string `json:"token_protected,omitempty"`
}

func (s *Store) loadStoredNgrokConfig() (storedNgrokConfig, error) {
	var raw string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, ngrokConfigSettingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return storedNgrokConfig{}, nil
	}
	if err != nil {
		return storedNgrokConfig{}, fmt.Errorf("load ngrok config: %w", err)
	}
	var cfg storedNgrokConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return storedNgrokConfig{}, fmt.Errorf("parse ngrok config: %w", err)
	}
	return cfg, nil
}

// GetNgrokConfig returns the current ngrok configuration without exposing the authtoken.
func (s *Store) GetNgrokConfig() (NgrokConfig, error) {
	stored, err := s.loadStoredNgrokConfig()
	if err != nil {
		return NgrokConfig{}, err
	}
	return NgrokConfig{
		Enabled:  stored.Enabled,
		Domain:   stored.Domain,
		HasToken: stored.TokenProtected != "",
	}, nil
}

// GetNgrokToken decrypts and returns the stored ngrok authtoken bytes.
// Callers must zero the returned slice after use.
func (s *Store) GetNgrokToken() ([]byte, error) {
	stored, err := s.loadStoredNgrokConfig()
	if err != nil {
		return nil, err
	}
	if stored.TokenProtected == "" {
		return nil, ErrNgrokTokenNotConfigured
	}
	return unprotectNgrokToken(stored.TokenProtected)
}

// SaveNgrokConfig persists ngrok settings, protecting any newly provided authtoken via DPAPI on Windows.
// If newToken is nil or empty and clearToken is false, the previously stored token is preserved.
func (s *Store) SaveNgrokConfig(enabled bool, domain string, newToken *string, clearToken bool) (NgrokConfig, error) {
	existing, err := s.loadStoredNgrokConfig()
	if err != nil {
		return NgrokConfig{}, err
	}

	next := storedNgrokConfig{
		Enabled:        enabled,
		Domain:         strings.ToLower(strings.TrimSpace(domain)),
		TokenProtected: existing.TokenProtected,
	}

	if clearToken {
		next.TokenProtected = ""
	} else if newToken != nil && strings.TrimSpace(*newToken) != "" {
		raw := []byte(strings.TrimSpace(*newToken))
		defer clear(raw)
		prot, err := protectNgrokToken(raw)
		if err != nil {
			return NgrokConfig{}, fmt.Errorf("protect ngrok token: %w", err)
		}
		next.TokenProtected = prot
	}

	data, err := json.Marshal(next)
	if err != nil {
		return NgrokConfig{}, fmt.Errorf("marshal ngrok config: %w", err)
	}
	_, err = s.db.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		ngrokConfigSettingsKey, string(data),
	)
	if err != nil {
		return NgrokConfig{}, fmt.Errorf("save ngrok config: %w", err)
	}

	return NgrokConfig{
		Enabled:  next.Enabled,
		Domain:   next.Domain,
		HasToken: next.TokenProtected != "",
	}, nil
}
