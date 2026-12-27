package relay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tts-adapter/internal/events"
	"tts-adapter/internal/store"
)

func TestValidateRelayURL(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"https://tts-relay.example.workers.dev", "https://tts-relay.example.workers.dev"},
		{"https://TTS-Relay.Example.workers.dev/", "https://tts-relay.example.workers.dev"},
		{"  https://relay.my-domain.com/  ", "https://relay.my-domain.com"},
	}
	for _, tc := range valid {
		got, err := ValidateRelayURL(tc.in)
		if err != nil {
			t.Errorf("ValidateRelayURL(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ValidateRelayURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"http://tts-relay.example.workers.dev",
		"ws://tts-relay.example.workers.dev",
		"https://127.0.0.1:8090",
		"https://169.254.169.254",
		"https://localhost",
		"https://foo.local",
		"https://service.internal",
		"https://intranet",
		"https://user:pass@tts-relay.example.workers.dev",
		"https://tts-relay.example.workers.dev/extra/path",
		"https://tts-relay.example.workers.dev/?token=abc",
		"https://tts-relay.example.workers.dev/#frag",
	}
	for _, raw := range invalid {
		if got, err := ValidateRelayURL(raw); err == nil {
			t.Errorf("ValidateRelayURL(%q) succeeded with %q, expected error", raw, got)
		}
	}
}

func TestRelayManagerEndToEndSyncAndDispatch(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	key1, err := st.CreateAPIKey("muse-connector")
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	expectedHash1 := sha256HexStr(key1.PlainKey)

	const relayToken = "ttsr_mock_relay_token_0123456789abcdef"

	// Mock relay server implementing relay-v1 WebSocket endpoint
	var mu sync.Mutex
	var syncedHashes [][]string
	syncEventCh := make(chan []string, 8)
	var serverConn *websocket.Conn
	connReadyCh := make(chan struct{}, 4)
	respCh := make(chan wsEnvelope, 4)

	mockRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_relay/connect" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Relay-Protocol") != ProtocolVersion {
			http.Error(w, "bad proto", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+relayToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		mu.Lock()
		serverConn = c
		mu.Unlock()
		select {
		case connReadyCh <- struct{}{}:
		default:
		}

		ctx := r.Context()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageText {
				continue
			}
			if string(data) == "ping" {
				_ = c.Write(ctx, websocket.MessageText, []byte("pong"))
				continue
			}
			var env wsEnvelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			switch env.Type {
			case "sync_key_hashes":
				mu.Lock()
				syncedHashes = append(syncedHashes, env.Hashes)
				mu.Unlock()
				ack, _ := json.Marshal(wsEnvelope{Type: "sync_ack", Count: len(env.Hashes)})
				_ = c.Write(ctx, websocket.MessageText, ack)
				select {
				case syncEventCh <- env.Hashes:
				default:
				}
			case "http_response":
				respCh <- env
			}
		}
	}))
	defer mockRelay.Close()

	// Public handler mock verifying header filtering and route dispatch
	pubHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			http.Error(w, "cookie should have been stripped", http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/speak" {
			if r.Header.Get("X-API-Key") != key1.PlainKey {
				http.Error(w, "bad key", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("X-Internal-Leak", "must-not-forward")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"job_id":"job-42","status":"queued"}`))
			return
		}
		http.NotFound(w, r)
	})

	tok := relayToken
	if _, err := st.SaveRelayConfig(true, mockRelay.URL, &tok, false); err != nil {
		t.Fatalf("save relay config: %v", err)
	}

	broker := events.NewBroker()
	mgr := NewManager(st, pubHandler, broker)
	mgr.allowInsecureForTest = true
	mgr.keepaliveInterval = 200 * time.Millisecond
	mgr.pongTimeout = 2 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Shutdown()

	// 1. Wait for initial hash sync
	select {
	case hashes := <-syncEventCh:
		if len(hashes) != 1 || hashes[0] != expectedHash1 {
			t.Fatalf("unexpected initial synced hashes: %v, want [%s]", hashes, expectedHash1)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial key hash sync")
	}

	// Wait briefly for sync_ack to update status
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		stSnap := mgr.Status()
		if stSnap.State == StateConnected && stSnap.SyncedKeyCount == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if stSnap := mgr.Status(); stSnap.State != StateConnected || stSnap.SyncedKeyCount != 1 {
		t.Fatalf("unexpected status after sync: %+v", stSnap)
	}

	// 2. Dispatch allowed POST /api/v1/speak over WebSocket
	mu.Lock()
	sc := serverConn
	mu.Unlock()
	reqFrame, _ := json.Marshal(wsEnvelope{
		Type:   "http_request",
		ID:     "req-1",
		Method: http.MethodPost,
		Path:   "/api/v1/speak",
		Headers: map[string]string{
			"x-api-key":    key1.PlainKey,
			"content-type": "application/json",
			"cookie":       "evil=1",
		},
		Body: `{"v":1}`,
	})
	if err := sc.Write(ctx, websocket.MessageText, reqFrame); err != nil {
		t.Fatalf("write http_request: %v", err)
	}

	select {
	case resp := <-respCh:
		if resp.ID != "req-1" || resp.Status != http.StatusAccepted {
			t.Fatalf("unexpected http_response: %+v", resp)
		}
		if resp.Headers["x-internal-leak"] != "" {
			t.Fatalf("disallowed response header leaked: %+v", resp.Headers)
		}
		if !strings.Contains(resp.Body, `"job-42"`) {
			t.Fatalf("unexpected body: %s", resp.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for http_response")
	}

	// 3. Disallowed path (/admin/api/keys) must be rejected with 404 by adapter defense-in-depth
	badFrame, _ := json.Marshal(wsEnvelope{
		Type:   "http_request",
		ID:     "req-admin",
		Method: http.MethodGet,
		Path:   "/admin/api/keys",
	})
	if err := sc.Write(ctx, websocket.MessageText, badFrame); err != nil {
		t.Fatalf("write bad http_request: %v", err)
	}
	select {
	case resp := <-respCh:
		if resp.ID != "req-admin" || resp.Status != http.StatusNotFound {
			t.Fatalf("expected 404 for /admin path, got: %+v", resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for 404 response")
	}

	// 4. Create a second API key and verify dynamic re-sync
	key2, err := st.CreateAPIKey("second-key")
	if err != nil {
		t.Fatalf("create second key: %v", err)
	}
	mgr.NotifyAPIKeysChanged()

	select {
	case hashes := <-syncEventCh:
		if len(hashes) != 2 {
			t.Fatalf("expected 2 synced hashes after key creation, got %d: %v", len(hashes), hashes)
		}
		want2 := sha256HexStr(key2.PlainKey)
		if hashes[0] != want2 && hashes[1] != want2 {
			t.Fatalf("new key hash %s missing from %v", want2, hashes)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for dynamic key hash re-sync")
	}

	// 5. Wrong token causes auth_error state
	badTok := "ttsr_wrong_token_0123456789abcdef"
	if _, err := st.SaveRelayConfig(true, mockRelay.URL, &badTok, false); err != nil {
		t.Fatalf("save bad token: %v", err)
	}
	mgr.ApplyConfig()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().State == StateAuthError {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if stSnap := mgr.Status(); stSnap.State != StateAuthError {
		t.Fatalf("expected StateAuthError with wrong token, got: %+v", stSnap)
	}
}

func sha256HexStr(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
