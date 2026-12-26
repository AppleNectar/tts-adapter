package store

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	BackendModeEmbedded = "embedded"
	BackendModeExternal = "external"
)

type Settings struct {
	BackendMode          string  `json:"backend_mode"`
	IrodoriBaseURL       string  `json:"irodori_base_url"`
	DefaultModel         string  `json:"default_model"`
	DefaultVoice         string  `json:"default_voice"`
	AutoPlay             bool    `json:"auto_play"`
	Volume               float64 `json:"volume"`
	Muted                bool    `json:"muted"`
	MaxHistory           int     `json:"max_history"`
	EmbeddedAutoStart    bool    `json:"embedded_auto_start"`
	EmbeddedThreads      int     `json:"embedded_threads"`
	EmbeddedPrecision    string  `json:"embedded_precision"`
	EmbeddedLowMemory    bool    `json:"embedded_low_memory"`
	EmbeddedCodecDecoder string  `json:"embedded_codec_decoder"`
}

func DefaultSettings() Settings {
	return Settings{
		BackendMode:          BackendModeEmbedded,
		IrodoriBaseURL:       "http://127.0.0.1:8080",
		DefaultModel:         "irodori-tts-v5-mf",
		DefaultVoice:         "none",
		AutoPlay:             true,
		Volume:               0.85,
		Muted:                false,
		MaxHistory:           500,
		EmbeddedAutoStart:    true,
		EmbeddedThreads:      0,
		EmbeddedPrecision:    "int8",
		EmbeddedLowMemory:    false,
		EmbeddedCodecDecoder: "original",
	}
}

func (s *Store) GetSettings() (Settings, error) {
	cfg := DefaultSettings()
	var raw string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = 'app_settings'`).Scan(&raw)
	if err != nil {
		// Return defaults on first run (embedded mode ready out of the box).
		return cfg, nil
	}

	// Detect legacy settings JSON saved before backend_mode existed so existing external-server
	// setups keep working seamlessly after upgrading.
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &rawMap); err != nil {
		return DefaultSettings(), nil
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultSettings(), nil
	}
	if _, hasMode := rawMap["backend_mode"]; !hasMode {
		cfg.BackendMode = BackendModeExternal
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
	switch strings.ToLower(strings.TrimSpace(cfg.BackendMode)) {
	case BackendModeEmbedded:
		cfg.BackendMode = BackendModeEmbedded
	case BackendModeExternal:
		cfg.BackendMode = BackendModeExternal
	default:
		cfg.BackendMode = BackendModeEmbedded
	}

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
	if cfg.EmbeddedThreads < 0 {
		cfg.EmbeddedThreads = 0
	}
	if cfg.EmbeddedThreads > 64 {
		cfg.EmbeddedThreads = 64
	}
	switch strings.ToLower(strings.TrimSpace(cfg.EmbeddedPrecision)) {
	case "int8", "bf16", "f32":
		cfg.EmbeddedPrecision = strings.ToLower(strings.TrimSpace(cfg.EmbeddedPrecision))
	default:
		cfg.EmbeddedPrecision = "int8"
	}
	switch strings.ToLower(strings.TrimSpace(cfg.EmbeddedCodecDecoder)) {
	case "original", "fast-24k", "w768-48k", "w384-48k":
		cfg.EmbeddedCodecDecoder = strings.ToLower(strings.TrimSpace(cfg.EmbeddedCodecDecoder))
	default:
		cfg.EmbeddedCodecDecoder = "original"
	}
}
