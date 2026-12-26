package store

import (
	"testing"
)

func TestSettingsFirstRunAndLegacyMigration(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Fresh DB defaults to embedded mode.
	cfg, err := st.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings (fresh): %v", err)
	}
	if cfg.BackendMode != BackendModeEmbedded {
		t.Fatalf("fresh DB backend_mode = %q, want %q", cfg.BackendMode, BackendModeEmbedded)
	}

	// Legacy settings JSON without backend_mode must fall back to external mode.
	legacyJSON := `{"irodori_base_url":"http://127.0.0.1:8080","default_model":"irodori-tts-v5-mf","default_voice":"myvoice","auto_play":true,"volume":0.8,"muted":false,"max_history":200}`
	if _, err := st.db.Exec(`INSERT INTO settings (key, value) VALUES ('app_settings', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, legacyJSON); err != nil {
		t.Fatalf("insert legacy settings: %v", err)
	}

	migrated, err := st.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings (legacy): %v", err)
	}
	if migrated.BackendMode != BackendModeExternal {
		t.Fatalf("legacy DB backend_mode = %q, want %q", migrated.BackendMode, BackendModeExternal)
	}
	if migrated.DefaultVoice != "myvoice" || migrated.MaxHistory != 200 {
		t.Fatalf("legacy fields lost: %+v", migrated)
	}
}
