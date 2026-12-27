package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"tts-adapter/internal/events"
	"tts-adapter/internal/store"
)

type State string

const (
	StateDisabled     State = "disabled"
	StateConnecting   State = "connecting"
	StateConnected    State = "connected"
	StateReconnecting State = "reconnecting"
	StateAuthError    State = "auth_error"
)

type Status struct {
	Enabled         bool    `json:"enabled"`
	State           State   `json:"state"`
	RelayURL        string  `json:"relay_url"`
	HasToken        bool    `json:"has_token"`
	SyncedKeyCount  int     `json:"synced_key_count"`
	LastConnectedAt *string `json:"last_connected_at,omitempty"`
	LastError       string  `json:"last_error,omitempty"`
	RequestsRelayed int64   `json:"requests_relayed"`
}

type wsEnvelope struct {
	Type    string            `json:"type"`
	ID      string            `json:"id,omitempty"`
	Method  string            `json:"method,omitempty"`
	Path    string            `json:"path,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
	Status  int               `json:"status,omitempty"`
	Hashes  []string          `json:"hashes,omitempty"`
	Count   int               `json:"count,omitempty"`
	Error   string            `json:"error,omitempty"`
}

// Manager maintains the outbound WebSocket connection to the user's Cloudflare Workers relay
// and dispatches incoming relayed HTTP requests to the existing public HTTP handler.
type Manager struct {
	store   *store.Store
	handler http.Handler
	broker  *events.Broker

	// Internal test hooks (unexported; never enabled in production).
	allowInsecureForTest bool
	keepaliveInterval    time.Duration
	pongTimeout          time.Duration

	mu              sync.Mutex
	rootCtx         context.Context
	loopCancel      context.CancelFunc
	loopDone        chan struct{}
	keySyncCh       chan struct{}
	status          Status
	requestsRelayed atomic.Int64
	onBlocked       func(method, path string, status int, reason string)
}

func NewManager(st *store.Store, publicHandler http.Handler, broker *events.Broker) *Manager {
	m := &Manager{
		store:             st,
		handler:           publicHandler,
		broker:            broker,
		keepaliveInterval: 30 * time.Second,
		pongTimeout:       90 * time.Second,
		keySyncCh:         make(chan struct{}, 1),
		status: Status{
			State: StateDisabled,
		},
	}
	if cfg, err := st.GetRelayConfig(); err == nil {
		m.status.Enabled = cfg.Enabled
		m.status.RelayURL = cfg.RelayURL
		m.status.HasToken = cfg.HasToken
	}
	return m
}

// SetOnBlocked registers an optional callback invoked when the adapter rejects a relayed request before dispatch.
func (m *Manager) SetOnBlocked(fn func(method, path string, status int, reason string)) {
	m.mu.Lock()
	m.onBlocked = fn
	m.mu.Unlock()
}

// Start begins managing the relay connection lifecycle based on persisted settings.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	m.rootCtx = ctx
	m.mu.Unlock()
	m.ApplyConfig()
}

// ApplyConfig reloads relay settings from the store and starts, restarts, or stops the connection loop.
func (m *Manager) ApplyConfig() {
	cfg, err := m.store.GetRelayConfig()
	if err != nil {
		log.Printf("[relay] failed to read config: %v", err)
		return
	}

	m.stopLoop()

	m.mu.Lock()
	rootCtx := m.rootCtx
	m.status.Enabled = cfg.Enabled
	m.status.RelayURL = cfg.RelayURL
	m.status.HasToken = cfg.HasToken
	m.status.SyncedKeyCount = 0

	if rootCtx == nil || !cfg.Enabled || cfg.RelayURL == "" || !cfg.HasToken {
		m.status.State = StateDisabled
		m.status.LastError = ""
		if cfg.Enabled && (cfg.RelayURL == "" || !cfg.HasToken) {
			m.status.LastError = "接続窓口の URL と接続用パスワードを入力してください"
		}
		snap := m.snapshotLocked()
		m.mu.Unlock()
		m.publishStatus(snap)
		return
	}

	loopCtx, cancel := context.WithCancel(rootCtx)
	done := make(chan struct{})
	m.loopCancel = cancel
	m.loopDone = done
	m.status.State = StateConnecting
	m.status.LastError = ""
	snap := m.snapshotLocked()
	m.mu.Unlock()

	m.publishStatus(snap)

	go m.runLoop(loopCtx, done, cfg.RelayURL)
}

// NotifyAPIKeysChanged triggers an immediate key-hash sync to the relay if connected.
func (m *Manager) NotifyAPIKeysChanged() {
	select {
	case m.keySyncCh <- struct{}{}:
	default:
	}
}

// Status returns a snapshot of the current relay state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

func (m *Manager) snapshotLocked() Status {
	st := m.status
	st.RequestsRelayed = m.requestsRelayed.Load()
	return st
}

// Shutdown cleanly closes any active relay connection and waits for background goroutines to exit.
func (m *Manager) Shutdown() {
	m.stopLoop()
}

func (m *Manager) stopLoop() {
	m.mu.Lock()
	cancel := m.loopCancel
	done := m.loopDone
	m.loopCancel = nil
	m.loopDone = nil
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

func (m *Manager) setStatus(fn func(*Status)) {
	m.mu.Lock()
	fn(&m.status)
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.publishStatus(snap)
}

func (m *Manager) publishStatus(st Status) {
	if m.broker != nil {
		m.broker.Publish("relay_status", st)
	}
}

func (m *Manager) runLoop(ctx context.Context, done chan struct{}, relayBaseURL string) {
	defer close(done)

	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			m.setStatus(func(s *Status) {
				s.State = StateDisabled
				s.SyncedKeyCount = 0
			})
			return
		}

		wsURL, err := m.buildWSURL(relayBaseURL)
		if err != nil {
			m.setStatus(func(s *Status) {
				s.State = StateAuthError
				s.LastError = err.Error()
			})
			return
		}

		sessionStart := time.Now()
		authErr, sessErr := m.runSession(ctx, wsURL)
		if ctx.Err() != nil {
			m.setStatus(func(s *Status) {
				s.State = StateDisabled
				s.SyncedKeyCount = 0
			})
			return
		}

		if time.Since(sessionStart) > 10*time.Second {
			backoff = time.Second
		}

		waitDur := jitterDuration(backoff)
		if authErr {
			waitDur = 30 * time.Second
			m.setStatus(func(s *Status) {
				s.State = StateAuthError
				s.SyncedKeyCount = 0
				s.LastError = sessErr.Error()
			})
		} else {
			errMsg := ""
			if sessErr != nil {
				errMsg = sessErr.Error()
			}
			m.setStatus(func(s *Status) {
				s.State = StateReconnecting
				s.SyncedKeyCount = 0
				s.LastError = errMsg
			})
			backoff = min(backoff*2, maxBackoff)
		}

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			m.setStatus(func(s *Status) {
				s.State = StateDisabled
				s.SyncedKeyCount = 0
			})
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) buildWSURL(relayBaseURL string) (string, error) {
	if m.allowInsecureForTest {
		u, err := url.Parse(strings.TrimRight(strings.TrimSpace(relayBaseURL), "/"))
		if err != nil {
			return "", err
		}
		scheme := "ws"
		if strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "wss") {
			scheme = "wss"
		}
		return fmt.Sprintf("%s://%s/_relay/connect", scheme, u.Host), nil
	}
	norm, err := ValidateRelayURL(relayBaseURL)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(norm)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("wss://%s/_relay/connect", u.Host), nil
}

func (m *Manager) newHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2: false, // WebSocket Upgrade requires HTTP/1.1
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if m.allowInsecureForTest {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ipAddr := range ips {
				if !isPublicIP(ipAddr.IP) {
					return nil, errors.New("リレー先がプライベートまたはローカル IP に解決されたため接続を拒否しました")
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr == nil {
				lastErr = errors.New("リレー先の IP アドレスを解決できませんでした")
			}
			return nil, lastErr
		},
	}

	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// Never follow redirects when sending RELAY_TOKEN
			return http.ErrUseLastResponse
		},
	}
}

// runSession dials and maintains a single WebSocket session until error or context cancellation.
// Returns (isAuthError, err).
func (m *Manager) runSession(ctx context.Context, wsURL string) (bool, error) {
	tokenBytes, err := m.store.GetRelayToken()
	if err != nil {
		return true, errors.New("接続用パスワードが設定されていません")
	}
	authHeader := "Bearer " + string(tokenBytes)
	clear(tokenBytes)

	headers := http.Header{}
	headers.Set("Authorization", authHeader)
	headers.Set("X-Relay-Protocol", ProtocolVersion)

	dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
	defer dialCancel()

	conn, resp, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPClient: m.newHTTPClient(),
		HTTPHeader: headers,
	})
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusUnauthorized, http.StatusForbidden:
				return true, errors.New("接続用パスワードが一致しません (401/403)。Cloudflare 側の RELAY_TOKEN と同じ値が入力されているか確認してください")
			case http.StatusServiceUnavailable:
				return true, errors.New("Cloudflare 側に RELAY_TOKEN が設定されていません (503)。Cloudflare の設定画面で登録してください")
			case http.StatusBadRequest:
				return true, errors.New("接続窓口のバージョンが一致しません (400)。Cloudflare 側を最新版へ更新してください")
			default:
				return false, fmt.Errorf("接続に失敗しました (HTTP %d)", resp.StatusCode)
			}
		}
		return false, fmt.Errorf("接続エラー: %w", err)
	}
	defer conn.CloseNow()

	conn.SetReadLimit(MaxWSMessageBytes)

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	m.setStatus(func(s *Status) {
		s.State = StateConnected
		s.LastConnectedAt = &nowStr
		s.LastError = ""
	})
	log.Printf("[relay] connected to %s", wsURL)

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	var writeMu sync.Mutex
	writeText := func(payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, wcancel := context.WithTimeout(sessCtx, 10*time.Second)
		defer wcancel()
		return conn.Write(wctx, websocket.MessageText, payload)
	}

	syncHashes := func() error {
		hashes, err := m.store.ListActiveAPIKeyHashes()
		if err != nil {
			return fmt.Errorf("load active api key hashes: %w", err)
		}
		raw, err := json.Marshal(wsEnvelope{
			Type:   "sync_key_hashes",
			Hashes: hashes,
		})
		if err != nil {
			return err
		}
		return writeText(raw)
	}

	// Immediately sync active API key hashes upon connect
	if err := syncHashes(); err != nil {
		return false, fmt.Errorf("初期APIキーハッシュ同期失敗: %w", err)
	}

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())

	// Keepalive + dynamic API key sync loop
	var bgWG sync.WaitGroup
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		ticker := time.NewTicker(m.keepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-sessCtx.Done():
				return
			case <-m.keySyncCh:
				if err := syncHashes(); err != nil {
					log.Printf("[relay] key hash sync failed: %v", err)
					sessCancel()
					return
				}
			case <-ticker.C:
				if time.Since(time.Unix(0, lastActivity.Load())) > m.pongTimeout {
					log.Printf("[relay] keepalive timed out, reconnecting")
					sessCancel()
					return
				}
				if err := writeText([]byte("ping")); err != nil {
					log.Printf("[relay] keepalive ping failed: %v", err)
					sessCancel()
					return
				}
			}
		}
	}()

	sem := make(chan struct{}, MaxInFlight)
	var reqWG sync.WaitGroup

	var readErr error
	for {
		msgType, data, err := conn.Read(sessCtx)
		if err != nil {
			readErr = err
			break
		}
		lastActivity.Store(time.Now().UnixNano())

		if msgType != websocket.MessageText {
			continue
		}
		if bytes.Equal(data, []byte("pong")) {
			continue
		}
		if bytes.Equal(data, []byte("ping")) {
			_ = writeText([]byte("pong"))
			continue
		}

		var env wsEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}

		switch env.Type {
		case "sync_ack":
			count := env.Count
			m.setStatus(func(s *Status) {
				s.SyncedKeyCount = count
			})
		case "sync_error":
			log.Printf("[relay] worker rejected key hash sync: %s", env.Error)
		case "http_request":
			reqEnv := env
			select {
			case sem <- struct{}{}:
				reqWG.Add(1)
				go func() {
					defer reqWG.Done()
					defer func() { <-sem }()
					respEnv := m.dispatchRequest(sessCtx, reqEnv)
					m.requestsRelayed.Add(1)
					raw, err := json.Marshal(respEnv)
					if err != nil {
						return
					}
					if err := writeText(raw); err != nil {
						log.Printf("[relay] failed to send http_response: %v", err)
					}
				}()
			default:
				busyResp, _ := json.Marshal(wsEnvelope{
					Type:   "http_response",
					ID:     reqEnv.ID,
					Status: http.StatusServiceUnavailable,
					Headers: map[string]string{
						"content-type": "application/json; charset=utf-8",
						"retry-after":  "1",
					},
					Body: `{"error":"adapter busy"}`,
				})
				_ = writeText(busyResp)
			}
		}
	}

	sessCancel()
	if ctx.Err() != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "shutdown")
	}
	bgWG.Wait()
	reqWG.Wait()

	if readErr != nil && ctx.Err() == nil {
		return false, fmt.Errorf("リレー接続が切断されました: %w", readErr)
	}
	return false, nil
}

func (m *Manager) dispatchRequest(ctx context.Context, env wsEnvelope) wsEnvelope {
	makeErr := func(status int, msg string) wsEnvelope {
		b, _ := json.Marshal(map[string]string{"error": msg})
		return wsEnvelope{
			Type:   "http_response",
			ID:     env.ID,
			Status: status,
			Headers: map[string]string{
				"content-type": "application/json; charset=utf-8",
			},
			Body: string(b),
		}
	}

	notifyBlocked := func(status int, reason string) {
		m.mu.Lock()
		cb := m.onBlocked
		m.mu.Unlock()
		if cb != nil {
			cb(env.Method, env.Path, status, reason)
		}
	}

	if env.ID == "" {
		notifyBlocked(http.StatusBadRequest, "missing request id")
		return makeErr(http.StatusBadRequest, "missing request id")
	}
	if !isAllowedRelayRoute(env.Method, env.Path) {
		notifyBlocked(http.StatusNotFound, "blocked route")
		return makeErr(http.StatusNotFound, "not found")
	}
	if len(env.Body) > MaxBodyBytes {
		notifyBlocked(http.StatusRequestEntityTooLarge, "request body too large")
		return makeErr(http.StatusRequestEntityTooLarge, "request body too large")
	}
	if m.handler == nil {
		return makeErr(http.StatusServiceUnavailable, "public handler unavailable")
	}

	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	var bodyReader io.Reader
	if env.Method == http.MethodPost {
		bodyReader = strings.NewReader(env.Body)
	}
	req, err := http.NewRequestWithContext(reqCtx, env.Method, "http://relay.local"+env.Path, bodyReader)
	if err != nil {
		return makeErr(http.StatusBadRequest, "invalid relayed request")
	}
	req.RemoteAddr = "127.0.0.1:0"

	for k, v := range env.Headers {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "authorization":
			req.Header.Set("Authorization", v)
		case "x-api-key":
			req.Header.Set("X-API-Key", v)
		case "content-type":
			req.Header.Set("Content-Type", v)
		}
	}

	rec := newLimitedResponseRecorder(MaxBodyBytes)
	m.handler.ServeHTTP(rec, req)

	if rec.overflow {
		return makeErr(http.StatusBadGateway, "upstream response too large")
	}

	outHeaders := make(map[string]string)
	if ct := rec.Header().Get("Content-Type"); ct != "" {
		outHeaders["content-type"] = ct
	}
	if ra := rec.Header().Get("Retry-After"); ra != "" {
		outHeaders["retry-after"] = ra
	}

	return wsEnvelope{
		Type:    "http_response",
		ID:      env.ID,
		Status:  rec.statusCode,
		Headers: outHeaders,
		Body:    rec.buf.String(),
	}
}

type limitedResponseRecorder struct {
	header     http.Header
	statusCode int
	buf        bytes.Buffer
	maxBytes   int
	overflow   bool
}

func newLimitedResponseRecorder(maxBytes int) *limitedResponseRecorder {
	return &limitedResponseRecorder{
		header:     make(http.Header),
		statusCode: http.StatusOK,
		maxBytes:   maxBytes,
	}
}

func (r *limitedResponseRecorder) Header() http.Header {
	return r.header
}

func (r *limitedResponseRecorder) WriteHeader(code int) {
	r.statusCode = code
}

func (r *limitedResponseRecorder) Write(p []byte) (int, error) {
	if r.buf.Len()+len(p) > r.maxBytes {
		r.overflow = true
		return 0, errors.New("response exceeds size limit")
	}
	return r.buf.Write(p)
}

func jitterDuration(base time.Duration) time.Duration {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return base
	}
	// +/- 20% jitter
	r := float64(binary.LittleEndian.Uint64(b[:])%400) / 1000.0 // 0.000 .. 0.399
	factor := 0.8 + r
	return time.Duration(float64(base) * factor)
}
