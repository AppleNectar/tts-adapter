package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"tts-adapter/internal/ngroktunnel"
)

func (s *Servers) handleAdminGetNgrok(w http.ResponseWriter, _ *http.Request) {
	if s.ngrok == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ngrok manager not initialized"})
		return
	}
	writeJSON(w, http.StatusOK, s.ngrok.Status())
}

func (s *Servers) handleAdminUpdateNgrok(w http.ResponseWriter, r *http.Request) {
	if s.ngrok == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ngrok manager not initialized"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var body struct {
		Enabled    bool    `json:"enabled"`
		Domain     string  `json:"domain"`
		Authtoken  *string `json:"authtoken,omitempty"`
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

	existing, err := s.store.GetNgrokConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load ngrok config"})
		return
	}

	normDomain, err := ngroktunnel.NormalizeAndValidateDomain(body.Domain)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	var newTokenPtr *string
	if !body.ClearToken && body.Authtoken != nil && strings.TrimSpace(*body.Authtoken) != "" {
		trimmed := strings.TrimSpace(*body.Authtoken)
		if err := ngroktunnel.ValidateAuthtoken(trimmed); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		newTokenPtr = &trimmed
	}

	willHaveToken := (!body.ClearToken && existing.HasToken) || newTokenPtr != nil
	if body.Enabled && !willHaveToken {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ngrok の Authtoken を入力してください"})
		return
	}

	// Keep ngrok and Cloudflare Workers relay mutually exclusive when enabling.
	if body.Enabled && s.relay != nil {
		if rc, err := s.store.GetRelayConfig(); err == nil && rc.Enabled {
			_, _ = s.store.SaveRelayConfig(false, rc.RelayURL, nil, false)
			s.relay.ApplyConfig()
		}
	}

	if _, err := s.store.SaveNgrokConfig(body.Enabled, normDomain, newTokenPtr, body.ClearToken); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save ngrok config"})
		return
	}

	s.ngrok.ApplyConfig()
	writeJSON(w, http.StatusOK, s.ngrok.Status())
}

func (s *Servers) handleAdminDisconnectNgrok(w http.ResponseWriter, _ *http.Request) {
	if s.ngrok == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ngrok manager not initialized"})
		return
	}
	existing, err := s.store.GetNgrokConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load ngrok config"})
		return
	}
	if _, err := s.store.SaveNgrokConfig(false, existing.Domain, nil, false); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update ngrok config"})
		return
	}
	s.ngrok.ApplyConfig()
	writeJSON(w, http.StatusOK, s.ngrok.Status())
}
