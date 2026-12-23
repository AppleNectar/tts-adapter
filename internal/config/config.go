package config

import (
	"flag"
	"os"
	"path/filepath"
)

// Config holds startup CLI flags.
type Config struct {
	PublicAddr  string
	AdminAddr   string
	DataDir     string
	NoTray      bool
	OpenUI      bool
	ShowVersion bool
}

// Parse parses command-line flags and resolves defaults.
func Parse() Config {
	exePath, err := os.Executable()
	defaultDataDir := "./data"
	if err == nil {
		defaultDataDir = filepath.Join(filepath.Dir(exePath), "data")
	}

	var cfg Config
	flag.StringVar(&cfg.PublicAddr, "public-addr", "127.0.0.1:8090", "Listen address for external TTS API (API key required)")
	flag.StringVar(&cfg.AdminAddr, "admin-addr", "127.0.0.1:8091", "Listen address for local Admin UI & API")
	flag.StringVar(&cfg.DataDir, "data-dir", defaultDataDir, "Directory for SQLite DB and generated audio files")
	flag.BoolVar(&cfg.NoTray, "no-tray", false, "Run without Windows system tray icon (headless mode)")
	flag.BoolVar(&cfg.OpenUI, "open", false, "Open Admin UI in default browser on startup")
	flag.BoolVar(&cfg.ShowVersion, "version", false, "Print version and exit")
	flag.Parse()

	return cfg
}
