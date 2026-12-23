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

// publicJobView is the sanitized job representation returned on the external API.
// Internal file paths and raw backend error messages are intentionally omitted.
type publicJobView struct {
	ID            string  `json:"id"`
	Text          string  `json:"text"`
	Model         string  `json:"model"`
	Voice         string  `json:"voice"`
	AutoPlay      bool    `json:"auto_play"`
	Status        string  `json:"status"`
	DurationMs    int64   `json:"duration_ms"`
	Error         string  `json:"error,omitempty"`
	CreatedAt     string  `json:"created_at"`
	SynthesizedAt *string `json:"synthesized_at,omitempty"`
	PlayedAt      *string `json:"played_at,omitempty"`
}

func toPublicJob(j *store.Job) publicJobView {
	v := publicJobView{
		ID:            j.ID,
		Text:          j.Text,
		Model:         j.Model,
		Voice:         j.Voice,
		AutoPlay:      j.AutoPlay,
		Status:        j.Status,
		DurationMs:    j.DurationMs,
		CreatedAt:     j.CreatedAt,
		SynthesizedAt: j.SynthesizedAt,
		PlayedAt:      j.PlayedAt,
	}
	if j.Status == store.StatusFailed {
		v.Error = "synthesis failed"
	}
	return v
}

func (s *Servers) publicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handlePublicHealth)
	mux.HandleFunc("POST /api/v1/speak", s.requireAPIKey(s.handlePublicSpeak))
	mux.HandleFunc("GET /api/v1/jobs/{id}", s.requireAPIKey(s.handlePublicGetJob))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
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

// handlePublicHealth returns minimal liveness status without exposing internal topology or errors.
func (s *Servers) handlePublicHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok",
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
		switch {
		case errors.Is(err, pipeline.ErrTextRequired), errors.Is(err, pipeline.ErrTextTooLong):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, pipeline.ErrQueueFull):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		}
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id": job.ID,
		"status": job.Status,
		"job":    toPublicJob(job),
	})
}

func (s *Servers) handlePublicGetJob(w http.ResponseWriter, r *http.Request, key *store.APIKey) {
	id := r.PathValue("id")
	job, err := s.store.GetJob(id)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	// Enforce ownership: each API key can only inspect jobs it created.
	if job.APIKeyID == nil || *job.APIKeyID != key.ID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		return
	}
	writeJSON(w, http.StatusOK, toPublicJob(job))
}
