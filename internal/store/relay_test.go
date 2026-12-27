package store

import (
	"bytes"
	"errors"
	"testing"
)

func TestRelayConfigDPAPIAndTokenLifecycle(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Default state
	cfg, err := st.GetRelayConfig()
	if err != nil {
		t.Fatalf("get default relay config: %v", err)
	}
	if cfg.Enabled || cfg.RelayURL != "" || cfg.HasToken {
		t.Fatalf("unexpected default relay config: %+v", cfg)
	}
	if _, err := st.GetRelayToken(); !errors.Is(err, ErrRelayTokenNotConfigured) {
		t.Fatalf("expected ErrRelayTokenNotConfigured, got: %v", err)
	}

	// Save with token
	tok := "ttsr_super_secret_token_0123456789abcdef"
	saved, err := st.SaveRelayConfig(true, "https://relay.example.workers.dev/", &tok, false)
	if err != nil {
		t.Fatalf("save relay config: %v", err)
	}
	if !saved.Enabled || saved.RelayURL != "https://relay.example.workers.dev" || !saved.HasToken {
		t.Fatalf("unexpected saved config: %+v", saved)
	}

	gotTok, err := st.GetRelayToken()
	if err != nil {
		t.Fatalf("get relay token: %v", err)
	}
	defer clear(gotTok)
	if !bytes.Equal(gotTok, []byte(tok)) {
		t.Fatalf("token mismatch")
	}

	// Verify DB does not contain plaintext token
	stored, err := st.loadStoredRelayConfig()
	if err != nil {
		t.Fatalf("load stored: %v", err)
	}
	if bytes.Contains([]byte(stored.TokenProtected), []byte(tok)) {
		t.Fatalf("stored token must not contain plaintext")
	}

	// Update URL without touching token -> token preserved
	empty := ""
	saved2, err := st.SaveRelayConfig(false, "https://relay2.example.workers.dev", &empty, false)
	if err != nil {
		t.Fatalf("update relay config: %v", err)
	}
	if saved2.Enabled || !saved2.HasToken || saved2.RelayURL != "https://relay2.example.workers.dev" {
		t.Fatalf("unexpected updated config: %+v", saved2)
	}
	gotTok2, err := st.GetRelayToken()
	if err != nil {
		t.Fatalf("get preserved token: %v", err)
	}
	defer clear(gotTok2)
	if !bytes.Equal(gotTok2, []byte(tok)) {
		t.Fatalf("preserved token mismatch")
	}

	// Clear token
	saved3, err := st.SaveRelayConfig(false, "https://relay2.example.workers.dev", nil, true)
	if err != nil {
		t.Fatalf("clear relay token: %v", err)
	}
	if saved3.HasToken {
		t.Fatalf("expected HasToken=false after clear")
	}
	if _, err := st.GetRelayToken(); !errors.Is(err, ErrRelayTokenNotConfigured) {
		t.Fatalf("expected ErrRelayTokenNotConfigured after clear, got: %v", err)
	}
}

func TestListActiveAPIKeyHashes(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	k1, err := st.CreateAPIKey("active-1")
	if err != nil {
		t.Fatalf("create k1: %v", err)
	}
	k2, err := st.CreateAPIKey("revoked-2")
	if err != nil {
		t.Fatalf("create k2: %v", err)
	}
	if err := st.RevokeAPIKey(k2.ID); err != nil {
		t.Fatalf("revoke k2: %v", err)
	}

	hashes, err := st.ListActiveAPIKeyHashes()
	if err != nil {
		t.Fatalf("list active hashes: %v", err)
	}
	if len(hashes) != 1 {
		t.Fatalf("expected 1 active hash, got %d", len(hashes))
	}
	if hashes[0] != hashKey(k1.PlainKey) {
		t.Fatalf("hash mismatch: got %s, want %s", hashes[0], hashKey(k1.PlainKey))
	}
}
