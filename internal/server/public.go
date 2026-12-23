package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"tts-adapter/internal/pipeline"
	"tts-adapter/internal/store"
)

func (s *Servers) publicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handlePublicHealth)
	mux.HandleFunc("POST /api/v1/speak", s.requireAPIKey(s.handlePublicSpeak))
	mux.HandleFunc("GET /api/v1/jobs/{id}", s.requireAPIKey(s.handlePublicGetJob))
	return mux
}

type authedHandler func(w http.ResponseWriter, r *http.Request, key *store.APIKey)

func (s *Servers) requireAPIKey(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rawKey := extractAPIKey(r)
		if rawKey == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "missing API key (use Authorization: Bearer <key> or X-API-Key header)",
			})
			return
		}
		key, err := s.store.ValidateAPIKey(rawKey)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "invalid or revoked API key",
			})
			return
		}
		next(w, r, key)
	}
}

func extractAPIKey(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
			return strings.TrimSpace(auth[7:])
		}
	}
	if xk := strings.TrimSpace(r.Header.Get("X-API-Key")); xk != "" {
		return xk
	}
	return ""
}

func (s *Servers) handlePublicHealth(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.store.GetSettings()
	irodoriHealth := s.irodori.CheckHealth(r.Context(), cfg.IrodoriBaseURL)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"irodori": irodoriHealth,
	})
}

type speakRequestBody struct {
	Text     string `json:"text"`
	Model    string `json:"model"`
	Voice    string `json:"voice"`
	AutoPlay *bool  `json:"auto_play"`
}

func (s *Servers) handlePublicSpeak(w http.ResponseWriter, r *http.Request, key *store.APIKey) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB max
	var body speakRequestBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "field 'text' is required"})
		return
	}

	keyID := key.ID
	job, err := s.pipeline.Submit(pipeline.SubmitRequest{
		APIKeyID:    &keyID,
		SourceLabel: key.Name,
		Text:        body.Text,
		Model:       body.Model,
		Voice:       body.Voice,
		AutoPlay:    body.AutoPlay,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id": job.ID,
		"status": job.Status,
		"job":    job,
	})
}

func (s *Servers) handlePublicGetJob(w http.ResponseWriter, r *http.Request, _ *store.APIKey) {
	id := r.PathValue("id")
	job, err := s.store.GetJob(id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, job)
}
