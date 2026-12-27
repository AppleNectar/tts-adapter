package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"tts-adapter/internal/embedded"
	"tts-adapter/internal/events"
	"tts-adapter/internal/irodori"
	"tts-adapter/internal/ngroktunnel"
	"tts-adapter/internal/pipeline"
	"tts-adapter/internal/relay"
	"tts-adapter/internal/store"
)

type Servers struct {
	publicAddr string
	adminAddr  string
	store      *store.Store
	irodori    *irodori.Client
	embedded   *embedded.Manager
	pipeline   *pipeline.Manager
	broker     *events.Broker
	relay      *relay.Manager
	ngrok      *ngroktunnel.Manager

	publicSrv  *http.Server
	adminSrv   *http.Server
	pubLimiter *tokenBucket
	accessLogs *accessLogStore
}

func New(publicAddr, adminAddr string, st *store.Store, ic *irodori.Client, emb *embedded.Manager, pm *pipeline.Manager, broker *events.Broker) *Servers {
	s := &Servers{
		publicAddr: publicAddr,
		adminAddr:  adminAddr,
		store:      st,
		irodori:    ic,
		embedded:   emb,
		pipeline:   pm,
		broker:     broker,
		pubLimiter: newTokenBucket(5.0, 30),
		accessLogs: newAccessLogStore(broker),
	}
	s.relay = relay.NewManager(st, s.publicHandlerWithVia("relay"), broker)
	s.relay.SetOnBlocked(func(method, path string, status int, reason string) {
		s.accessLogs.Record(AccessLogEntry{
			Via:      "relay",
			Method:   method,
			Path:     path,
			Status:   status,
			ClientIP: "cloudflare-relay",
			Reason:   reason,
		})
	})
	s.ngrok = ngroktunnel.NewManager(st, s.publicHandlerWithVia("ngrok"), broker)
	s.ngrok.SetOnBlocked(func(r *http.Request, status int, reason string) {
		s.accessLogs.Record(AccessLogEntry{
			Via:       "ngrok",
			Method:    r.Method,
			Path:      r.URL.Path,
			Status:    status,
			ClientIP:  extractDisplayClientIP(r, "ngrok"),
			UserAgent: r.UserAgent(),
			Reason:    reason,
		})
	})
	s.publicSrv = &http.Server{
		Addr:              publicAddr,
		Handler:           s.publicHandlerWithVia("local"),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	s.adminSrv = &http.Server{
		Addr:              adminAddr,
		Handler:           s.adminHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return s
}

// Start binds both listeners synchronously so port conflicts fail fast, then serves in background goroutines.
func (s *Servers) Start() error {
	pubLn, err := net.Listen("tcp", s.publicAddr)
	if err != nil {
		return fmt.Errorf("listen public (%s): %w", s.publicAddr, err)
	}
	admLn, err := net.Listen("tcp", s.adminAddr)
	if err != nil {
		_ = pubLn.Close()
		return fmt.Errorf("listen admin (%s): %w", s.adminAddr, err)
	}

	s.publicAddr = pubLn.Addr().String()
	s.adminAddr = admLn.Addr().String()

	go func() {
		log.Printf("[server] External TTS API listening on http://%s", s.publicAddr)
		if err := s.publicSrv.Serve(pubLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[server] public server error: %v", err)
		}
	}()

	go func() {
		log.Printf("[server] Admin UI & API listening on http://%s", s.adminAddr)
		if err := s.adminSrv.Serve(admLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[server] admin server error: %v", err)
		}
	}()

	return nil
}

func (s *Servers) AdminURL() string {
	return "http://" + s.adminAddr
}

func (s *Servers) PublicAddr() string {
	return s.publicAddr
}

func (s *Servers) StartExternal(ctx context.Context) {
	if s.ngrok != nil {
		s.ngrok.Start(ctx)
	}
	if s.relay != nil {
		s.relay.Start(ctx)
	}
}

func (s *Servers) Relay() *relay.Manager {
	return s.relay
}

func (s *Servers) Ngrok() *ngroktunnel.Manager {
	return s.ngrok
}

func (s *Servers) Shutdown(ctx context.Context) {
	if s.ngrok != nil {
		s.ngrok.Shutdown()
	}
	if s.relay != nil {
		s.relay.Shutdown()
	}
	_ = s.publicSrv.Shutdown(ctx)
	_ = s.adminSrv.Shutdown(ctx)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
