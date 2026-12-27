package ngroktunnel

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.ngrok.com/ngrok/v2"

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
	Domain          string  `json:"domain"`
	PublicURL       string  `json:"public_url,omitempty"`
	HasToken        bool    `json:"has_token"`
	LastConnectedAt *string `json:"last_connected_at,omitempty"`
	LastError       string  `json:"last_error,omitempty"`
	RequestsHandled int64   `json:"requests_handled"`
}

type activeListener struct {
	ln         net.Listener
	publicURL  string
	done       <-chan struct{}
	disconnect func()
}

type listenFn func(ctx context.Context, token string, domain string, onEvent func(ngrok.Event)) (*activeListener, error)

// Manager manages an embedded ngrok-go tunnel directly attached to the public HTTP handler.
// Neither the Admin UI/API nor the TTS backend is ever exposed through this tunnel.
type Manager struct {
	store   *store.Store
	handler http.Handler
	broker  *events.Broker
	listen  listenFn

	mu              sync.Mutex
	rootCtx         context.Context
	loopCancel      context.CancelFunc
	loopDone        chan struct{}
	status          Status
	requestsHandled atomic.Int64
	onBlocked       func(r *http.Request, status int, reason string)
}

func NewManager(st *store.Store, publicHandler http.Handler, broker *events.Broker) *Manager {
	m := &Manager{
		store:   st,
		handler: publicHandler,
		broker:  broker,
		listen:  defaultNgrokListen,
		status: Status{
			State: StateDisabled,
		},
	}
	if cfg, err := st.GetNgrokConfig(); err == nil {
		m.status.Enabled = cfg.Enabled
		m.status.Domain = cfg.Domain
		m.status.HasToken = cfg.HasToken
	}
	return m
}

// SetOnBlocked registers an optional callback invoked when the route guard rejects a request.
func (m *Manager) SetOnBlocked(fn func(r *http.Request, status int, reason string)) {
	m.mu.Lock()
	m.onBlocked = fn
	m.mu.Unlock()
}

func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	m.rootCtx = ctx
	m.mu.Unlock()
	m.ApplyConfig()
}

func (m *Manager) ApplyConfig() {
	cfg, err := m.store.GetNgrokConfig()
	if err != nil {
		log.Printf("[ngrok] failed to read config: %v", err)
		return
	}

	m.stopLoop()

	m.mu.Lock()
	rootCtx := m.rootCtx
	m.status.Enabled = cfg.Enabled
	m.status.Domain = cfg.Domain
	m.status.HasToken = cfg.HasToken
	m.status.PublicURL = ""

	if rootCtx == nil || !cfg.Enabled || !cfg.HasToken {
		m.status.State = StateDisabled
		m.status.LastError = ""
		if cfg.Enabled && !cfg.HasToken {
			m.status.LastError = "ngrok の Authtoken を入力してください"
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
	go m.runLoop(loopCtx, done, cfg.Domain)
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

func (m *Manager) snapshotLocked() Status {
	st := m.status
	st.RequestsHandled = m.requestsHandled.Load()
	return st
}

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
		case <-time.After(6 * time.Second):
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
		m.broker.Publish("ngrok_status", st)
	}
}

func (m *Manager) runLoop(ctx context.Context, done chan struct{}, domain string) {
	defer close(done)

	backoff := 2 * time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			m.setStatus(func(s *Status) {
				s.State = StateDisabled
				s.PublicURL = ""
			})
			return
		}

		sessionStart := time.Now()
		authErr, sessErr := m.runSession(ctx, domain)
		if ctx.Err() != nil {
			m.setStatus(func(s *Status) {
				s.State = StateDisabled
				s.PublicURL = ""
			})
			return
		}

		if time.Since(sessionStart) > 15*time.Second {
			backoff = 2 * time.Second
		}

		waitDur := jitterDuration(backoff)
		if authErr {
			waitDur = 30 * time.Second
			m.setStatus(func(s *Status) {
				s.State = StateAuthError
				s.PublicURL = ""
				s.LastError = sessErr.Error()
			})
		} else {
			errMsg := ""
			if sessErr != nil {
				errMsg = sessErr.Error()
			}
			m.setStatus(func(s *Status) {
				s.State = StateReconnecting
				s.PublicURL = ""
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
				s.PublicURL = ""
			})
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) runSession(ctx context.Context, domain string) (bool, error) {
	tokenBytes, err := m.store.GetNgrokToken()
	if err != nil {
		return true, errors.New("ngrok の Authtoken が設定されていません")
	}
	tokenStr := string(tokenBytes)
	clear(tokenBytes)

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	// Enforce a 20s timeout only during initial Connect/Listen; once established,
	// sessCtx must stay alive for the full lifetime of the ngrok session and endpoint.
	connectTimer := time.AfterFunc(20*time.Second, sessCancel)
	al, err := m.listen(sessCtx, tokenStr, domain, func(ev ngrok.Event) {
		switch e := ev.(type) {
		case *ngrok.EventAgentDisconnected:
			if ctx.Err() == nil {
				msg := "ngrok との接続が一時的に切れました（自動再接続中）"
				if e != nil && e.Error != nil {
					msg = translateNgrokError(e.Error)
				}
				m.setStatus(func(s *Status) {
					s.State = StateReconnecting
					s.LastError = msg
				})
			}
		case *ngrok.EventAgentConnectSucceeded:
			if ctx.Err() == nil {
				nowStr := time.Now().UTC().Format(time.RFC3339Nano)
				m.setStatus(func(s *Status) {
					if s.PublicURL != "" {
						s.State = StateConnected
						s.LastConnectedAt = &nowStr
						s.LastError = ""
					}
				})
			}
		}
	})
	timerStopped := connectTimer.Stop()
	if err != nil {
		if !timerStopped && ctx.Err() == nil {
			return false, errors.New("ngrok への接続がタイムアウトしました")
		}
		return isNgrokConfigOrAuthError(err), errors.New(translateNgrokError(err))
	}
	if !timerStopped {
		_ = al.ln.Close()
		if al.disconnect != nil {
			al.disconnect()
		}
		return false, errors.New("ngrok への接続がタイムアウトしました")
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	m.setStatus(func(s *Status) {
		s.State = StateConnected
		s.PublicURL = al.publicURL
		s.LastConnectedAt = &nowStr
		s.LastError = ""
	})
	log.Printf("[ngrok] tunnel active at %s", al.publicURL)

	srv := &http.Server{
		Handler:           m.guardedPublicHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- srv.Serve(al.ln)
	}()

	var exitErr error
	select {
	case <-ctx.Done():
	case <-al.done:
		exitErr = errors.New("ngrok トンネルが終了しました")
	case err := <-serveErrCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			exitErr = err
		}
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = srv.Shutdown(shutCtx)
	shutCancel()
	_ = al.ln.Close()
	if al.disconnect != nil {
		al.disconnect()
	}

	if ctx.Err() != nil {
		return false, nil
	}
	if exitErr != nil {
		return isNgrokConfigOrAuthError(exitErr), errors.New(translateNgrokError(exitErr))
	}
	return false, errors.New("ngrok 接続が切断されました")
}

// guardedPublicHandler enforces strict route allowlist and safe response headers as defense-in-depth.
func (m *Manager) guardedPublicHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if !isAllowedPublicRoute(r.Method, r.URL.Path) {
			m.mu.Lock()
			cb := m.onBlocked
			m.mu.Unlock()
			if cb != nil {
				cb(r, http.StatusNotFound, "blocked route")
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
			return
		}
		m.requestsHandled.Add(1)
		if m.handler == nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"public handler unavailable"}`))
			return
		}
		m.handler.ServeHTTP(w, r)
	})
}

func defaultNgrokListen(ctx context.Context, token string, domain string, onEvent func(ngrok.Event)) (*activeListener, error) {
	agentOpts := []ngrok.AgentOption{
		ngrok.WithAuthtoken(token),
		ngrok.WithClientInfo("tts-adapter", "1.0"),
	}
	if onEvent != nil {
		agentOpts = append(agentOpts, ngrok.WithEventHandler(onEvent))
	}
	agent, err := ngrok.NewAgent(agentOpts...)
	if err != nil {
		return nil, err
	}
	if err := agent.Connect(ctx); err != nil {
		return nil, err
	}

	var epOpts []ngrok.EndpointOption
	if domain != "" {
		epOpts = append(epOpts, ngrok.WithURL("https://"+domain))
	}
	ln, err := agent.Listen(ctx, epOpts...)
	if err != nil {
		_ = agent.Disconnect()
		return nil, err
	}
	pubURL := ""
	if u := ln.URL(); u != nil {
		pubURL = strings.TrimRight(u.String(), "/")
	}
	return &activeListener{
		ln:        ln,
		publicURL: pubURL,
		done:      ln.Done(),
		disconnect: func() {
			_ = agent.Disconnect()
		},
	}, nil
}

func isNgrokConfigOrAuthError(err error) bool {
	var ngErr ngrok.Error
	if errors.As(err, &ngErr) {
		code := ngErr.Code()
		switch {
		case strings.HasPrefix(code, "ERR_NGROK_10"): // Invalid / revoked / missing authtoken
			return true
		case code == "ERR_NGROK_313", code == "ERR_NGROK_314", code == "ERR_NGROK_320", code == "ERR_NGROK_334", code == "ERR_NGROK_15002":
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "authtoken") || strings.Contains(msg, "authentication failed")
}

func translateNgrokError(err error) string {
	if err == nil {
		return ""
	}
	var ngErr ngrok.Error
	if errors.As(err, &ngErr) {
		code := ngErr.Code()
		switch {
		case strings.HasPrefix(code, "ERR_NGROK_10"):
			return fmt.Sprintf("ngrok の認証に失敗しました (%s)。Authtoken が正しくコピーされているか確認してください", code)
		case code == "ERR_NGROK_334":
			return fmt.Sprintf("指定した固定ドメインはすでに別の場所で接続中です (%s)。他の端末や ngrok を停止してから再接続してください", code)
		case code == "ERR_NGROK_313", code == "ERR_NGROK_314", code == "ERR_NGROK_320", code == "ERR_NGROK_15002":
			return fmt.Sprintf("固定ドメインの設定エラー (%s)。ngrok ダッシュボードの「Domains」にあるご自身の固定ドメインを確認してください", code)
		default:
			return fmt.Sprintf("ngrok 接続エラー (%s)", code)
		}
	}
	return fmt.Sprintf("ngrok 接続エラー: %v", err)
}

func jitterDuration(base time.Duration) time.Duration {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return base
	}
	r := float64(binary.LittleEndian.Uint64(b[:])%400) / 1000.0
	return time.Duration(float64(base) * (0.8 + r))
}
