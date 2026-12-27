package ngroktunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.ngrok.com/ngrok/v2"

	"tts-adapter/internal/events"
	"tts-adapter/internal/store"
)

func TestNormalizeAndValidateDomain(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"my-app.ngrok-free.app", "my-app.ngrok-free.app"},
		{"MY-APP.ngrok-free.dev/", "my-app.ngrok-free.dev"},
		{"https://my-app.ngrok-free.app/", "my-app.ngrok-free.app"},
		{"https://my-app.ngrok-free.app", "my-app.ngrok-free.app"},
	}
	for _, tc := range valid {
		got, err := NormalizeAndValidateDomain(tc.in)
		if err != nil {
			t.Errorf("NormalizeAndValidateDomain(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("NormalizeAndValidateDomain(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"http://my-app.ngrok-free.app",
		"https://my-app.ngrok-free.app/path",
		"https://my-app.ngrok-free.app?a=1",
		"https://user:pass@my-app.ngrok-free.app",
		"127.0.0.1",
		"localhost",
		"foo.local",
		"foo.internal",
		"singlelabel",
		"bad domain.ngrok-free.app",
	}
	for _, raw := range invalid {
		if got, err := NormalizeAndValidateDomain(raw); err == nil {
			t.Errorf("NormalizeAndValidateDomain(%q) succeeded with %q, expected error", raw, got)
		}
	}
}

func TestNgrokManagerLifecycleAndRouteGuard(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	tok := "2test_ngrok_authtoken_0123456789abcdef"
	if _, err := st.SaveNgrokConfig(true, "demo.ngrok-free.app", &tok, false); err != nil {
		t.Fatalf("save ngrok config: %v", err)
	}

	pubHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	broker := events.NewBroker()
	mgr := NewManager(st, pubHandler, broker)

	var localAddr string
	mgr.listen = func(ctx context.Context, token string, domain string, onEvent func(ngrok.Event)) (*activeListener, error) {
		if token != tok {
			return nil, errors.New("authentication failed: invalid authtoken")
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		localAddr = ln.Addr().String()
		// Mirror ngrok/v2 behavior: closing ctx terminates the active tunnel immediately.
		doneCh := make(chan struct{})
		go func() {
			<-ctx.Done()
			_ = ln.Close()
			close(doneCh)
		}()
		return &activeListener{
			ln:        ln,
			publicURL: "https://" + domain,
			done:      doneCh,
		}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Shutdown()

	// Wait for connected state
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().State == StateConnected {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stSnap := mgr.Status()
	if stSnap.State != StateConnected || stSnap.PublicURL != "https://demo.ngrok-free.app" {
		t.Fatalf("unexpected connected status: %+v", stSnap)
	}

	// 1. Allowed route (/api/v1/health) passes through
	resp, err := http.Get("http://" + localAddr + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET health over tunnel: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("unexpected health response: code=%d body=%s", resp.StatusCode, string(body))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}

	// 2. Disallowed route (/admin/api/keys) is blocked with 404 before hitting handler
	resp2, err := http.Get("http://" + localAddr + "/admin/api/keys")
	if err != nil {
		t.Fatalf("GET admin over tunnel: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for /admin path, got %d", resp2.StatusCode)
	}

	if mgr.Status().RequestsHandled != 1 {
		t.Fatalf("expected RequestsHandled=1, got %d", mgr.Status().RequestsHandled)
	}

	// 3. Invalid authtoken enters auth_error state
	badTok := "2bad_ngrok_authtoken_0123456789abcdef"
	if _, err := st.SaveNgrokConfig(true, "demo.ngrok-free.app", &badTok, false); err != nil {
		t.Fatalf("save bad token: %v", err)
	}
	mgr.ApplyConfig()

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().State == StateAuthError {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mgr.Status().State != StateAuthError {
		t.Fatalf("expected StateAuthError, got %+v", mgr.Status())
	}
}
