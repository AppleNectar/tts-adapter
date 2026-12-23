package store

import (
	"encoding/json"
	"fmt"
	"strings"
)

type Settings struct {
	IrodoriBaseURL string  `json:"irodori_base_url"`
	DefaultModel   string  `json:"default_model"`
	DefaultVoice   string  `json:"default_voice"`
	AutoPlay       bool    `json:"auto_play"`
	Volume         float64 `json:"volume"`
	Muted          bool    `json:"muted"`
	MaxHistory     int     `json:"max_history"`
}

func DefaultSettings() Settings {
	return Settings{
		IrodoriBaseURL: "http://127.0.0.1:8080",
		DefaultModel:   "irodori-tts-v5-mf",
		DefaultVoice:   "none",
		AutoPlay:       true,
		Volume:         0.85,
		Muted:          false,
		MaxHistory:     500,
	}
}

func (s *Store) GetSettings() (Settings, error) {
	cfg := DefaultSettings()
	var raw string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = 'app_settings'`).Scan(&raw)
	if err != nil {
		// Return defaults on first run
		return cfg, nil
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultSettings(), nil
	}
	normalizeSettings(&cfg)
	return cfg, nil
}

func (s *Store) SaveSettings(cfg Settings) (Settings, error) {
	normalizeSettings(&cfg)
	data, err := json.Marshal(cfg)
	if err != nil {
		return cfg, fmt.Errorf("marshal settings: %w", err)
	}
	_, err = s.db.Exec(
		`INSERT INTO settings (key, value) VALUES ('app_settings', ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		string(data),
	)
	if err != nil {
		return cfg, fmt.Errorf("save settings: %w", err)
	}
	return cfg, nil
}

func normalizeSettings(cfg *Settings) {
	cfg.IrodoriBaseURL = strings.TrimRight(strings.TrimSpace(cfg.IrodoriBaseURL), "/")
	if cfg.IrodoriBaseURL == "" {
		cfg.IrodoriBaseURL = "http://127.0.0.1:8080"
	}
	cfg.DefaultModel = strings.TrimSpace(cfg.DefaultModel)
	if cfg.DefaultModel == "" {
		cfg.DefaultModel = "irodori-tts-v5-mf"
	}
	cfg.DefaultVoice = strings.TrimSpace(cfg.DefaultVoice)
	if cfg.DefaultVoice == "" {
		cfg.DefaultVoice = "none"
	}
	if cfg.Volume < 0 {
		cfg.Volume = 0
	}
	if cfg.Volume > 1 {
		cfg.Volume = 1
	}
	if cfg.MaxHistory < 0 {
		cfg.MaxHistory = 0
	}
}
