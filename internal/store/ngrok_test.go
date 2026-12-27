package store

import (
	"bytes"
	"errors"
	"testing"
)

func TestNgrokConfigDPAPIAndTokenLifecycle(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg, err := st.GetNgrokConfig()
	if err != nil {
		t.Fatalf("get default ngrok config: %v", err)
	}
	if cfg.Enabled || cfg.Domain != "" || cfg.HasToken {
		t.Fatalf("unexpected default ngrok config: %+v", cfg)
	}
	if _, err := st.GetNgrokToken(); !errors.Is(err, ErrNgrokTokenNotConfigured) {
		t.Fatalf("expected ErrNgrokTokenNotConfigured, got: %v", err)
	}

	tok := "2abcDEF_sample_ngrok_authtoken_0123456789"
	saved, err := st.SaveNgrokConfig(true, "My-App.ngrok-free.app", &tok, false)
	if err != nil {
		t.Fatalf("save ngrok config: %v", err)
	}
	if !saved.Enabled || saved.Domain != "my-app.ngrok-free.app" || !saved.HasToken {
		t.Fatalf("unexpected saved config: %+v", saved)
	}

	gotTok, err := st.GetNgrokToken()
	if err != nil {
		t.Fatalf("get ngrok token: %v", err)
	}
	defer clear(gotTok)
	if !bytes.Equal(gotTok, []byte(tok)) {
		t.Fatalf("token mismatch")
	}

	stored, err := st.loadStoredNgrokConfig()
	if err != nil {
		t.Fatalf("load stored: %v", err)
	}
	if bytes.Contains([]byte(stored.TokenProtected), []byte(tok)) {
		t.Fatalf("stored ngrok token must not contain plaintext")
	}

	// Preserve token when omitted
	empty := ""
	saved2, err := st.SaveNgrokConfig(false, "other.ngrok-free.dev", &empty, false)
	if err != nil {
		t.Fatalf("update ngrok config: %v", err)
	}
	if saved2.Enabled || !saved2.HasToken || saved2.Domain != "other.ngrok-free.dev" {
		t.Fatalf("unexpected updated config: %+v", saved2)
	}

	// Clear token
	saved3, err := st.SaveNgrokConfig(false, "other.ngrok-free.dev", nil, true)
	if err != nil {
		t.Fatalf("clear ngrok token: %v", err)
	}
	if saved3.HasToken {
		t.Fatalf("expected HasToken=false after clear")
	}
	if _, err := st.GetNgrokToken(); !errors.Is(err, ErrNgrokTokenNotConfigured) {
		t.Fatalf("expected ErrNgrokTokenNotConfigured after clear, got: %v", err)
	}
}
