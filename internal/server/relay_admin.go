package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"tts-adapter/internal/relay"
)

func (s *Servers) handleAdminGetRelay(w http.ResponseWriter, _ *http.Request) {
	if s.relay == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "relay manager not initialized"})
		return
	}
	writeJSON(w, http.StatusOK, s.relay.Status())
}

func (s *Servers) handleAdminUpdateRelay(w http.ResponseWriter, r *http.Request) {
	if s.relay == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "relay manager not initialized"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var body struct {
		Enabled    bool    `json:"enabled"`
		RelayURL   string  `json:"relay_url"`
		RelayToken *string `json:"relay_token,omitempty"`
		ClearToken bool    `json:"clear_token,omitempty"`
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unexpected trailing data in JSON body"})
		return
	}

	existing, err := s.store.GetRelayConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load relay config"})
		return
	}

	normalizedURL := ""
	if strings.TrimSpace(body.RelayURL) != "" {
		normalizedURL, err = relay.ValidateRelayURL(body.RelayURL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	} else if body.Enabled {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "接続窓口の URL を入力してください"})
		return
	}

	var newTokenPtr *string
	if !body.ClearToken && body.RelayToken != nil && strings.TrimSpace(*body.RelayToken) != "" {
		trimmed := strings.TrimSpace(*body.RelayToken)
		if err := relay.ValidateRelayToken(trimmed); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		newTokenPtr = &trimmed
	}

	willHaveToken := (!body.ClearToken && existing.HasToken) || newTokenPtr != nil
	if body.Enabled && !willHaveToken {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "接続用パスワードを入力してください"})
		return
	}

	// Keep Cloudflare Workers relay and ngrok mutually exclusive when enabling.
	if body.Enabled && s.ngrok != nil {
		if nc, err := s.store.GetNgrokConfig(); err == nil && nc.Enabled {
			_, _ = s.store.SaveNgrokConfig(false, nc.Domain, nil, false)
			s.ngrok.ApplyConfig()
		}
	}

	if _, err := s.store.SaveRelayConfig(body.Enabled, normalizedURL, newTokenPtr, body.ClearToken); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save relay config"})
		return
	}

	s.relay.ApplyConfig()
	writeJSON(w, http.StatusOK, s.relay.Status())
}

func (s *Servers) handleAdminDisconnectRelay(w http.ResponseWriter, _ *http.Request) {
	if s.relay == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "relay manager not initialized"})
		return
	}
	existing, err := s.store.GetRelayConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load relay config"})
		return
	}
	if _, err := s.store.SaveRelayConfig(false, existing.RelayURL, nil, false); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update relay config"})
		return
	}
	s.relay.ApplyConfig()
	writeJSON(w, http.StatusOK, s.relay.Status())
}

func (s *Servers) handleAdminGenerateRelayToken(w http.ResponseWriter, _ *http.Request) {
	tok, err := relay.GenerateRelayToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to generate token"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"relay_token": tok,
	})
}
