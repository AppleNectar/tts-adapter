package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"tts-adapter/internal/e2ee"
	"tts-adapter/internal/pipeline"
	"tts-adapter/internal/store"
)

// publicJobView is the sanitized job metadata returned on the external API.
// Plaintext fields (text, model, voice, auto_play), internal file paths, and raw backend errors
// are intentionally omitted so decrypted content is never echoed back across untrusted networks.
type publicJobView struct {
	ID            string  `json:"id"`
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
	return s.publicHandlerWithVia("local")
}

func (s *Servers) publicHandlerWithVia(via string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.requireRateLimit(s.requireAPIKey(s.handlePublicHealth)))
	mux.HandleFunc("POST /api/v1/speak", s.requireRateLimit(s.requireAPIKey(s.handlePublicSpeak)))
	mux.HandleFunc("GET /api/v1/jobs/{id}", s.requireRateLimit(s.requireAPIKey(s.handlePublicGetJob)))
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
	return s.wrapAccessLog(via, base)
}

func (s *Servers) requireRateLimit(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.pubLimiter != nil && !s.pubLimiter.Allow() {
			setAccessLogReason(r, "rate limit exceeded")
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{
				"error": "rate limit exceeded",
			})
			return
		}
		next(w, r)
	}
}

type authedHandler func(w http.ResponseWriter, r *http.Request, key *store.APIKey)

func (s *Servers) requireAPIKey(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rawKey := extractAPIKey(r)
		if rawKey == "" {
			setAccessLogReason(r, "missing API key")
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "missing API key (use Authorization: Bearer <key> or X-API-Key header)",
			})
			return
		}
		key, err := s.store.ValidateAPIKey(rawKey)
		if err != nil {
			setAccessLogReason(r, "invalid or revoked API key")
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "invalid or revoked API key",
			})
			return
		}
		setAccessLogAuthKey(r, key.Name, key.KeyPrefix)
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

// handlePublicHealth returns minimal liveness status to authenticated callers without exposing internal topology or errors.
func (s *Servers) handlePublicHealth(w http.ResponseWriter, _ *http.Request, _ *store.APIKey) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status": "ok",
	})
}

// handlePublicSpeak requires an E2EE v1 encrypted envelope; plaintext requests are unconditionally rejected.
func (s *Servers) handlePublicSpeak(w http.ResponseWriter, r *http.Request, key *store.APIKey) {
	r.Body = http.MaxBytesReader(w, r.Body, e2ee.MaxEnvelopeBytes)
	var env e2ee.Envelope
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&env); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			setAccessLogReason(r, "request body too large")
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		setAccessLogReason(r, "invalid JSON body")
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		setAccessLogReason(r, "trailing JSON data")
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unexpected trailing data in JSON body"})
		return
	}

	// Reject plaintext payloads explicitly.
	if env.Version == 0 && env.Ciphertext == "" {
		setAccessLogReason(r, "plaintext request rejected")
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "encrypted E2EE envelope is required (plaintext requests are not allowed)",
		})
		return
	}
	if err := e2ee.ValidateEnvelopeHeader(env); err != nil {
		setAccessLogReason(r, "invalid E2EE envelope")
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	privKey, err := s.store.GetE2EEPrivateKey(env.KeyID)
	if err != nil {
		if errors.Is(err, store.ErrE2EEKeyNotFound) || errors.Is(err, store.ErrE2EEKeyRevoked) {
			setAccessLogReason(r, "unknown or revoked E2EE key")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown or revoked encryption key"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	defer clear(privKey)

	now := time.Now().UTC()
	payload, err := e2ee.Decrypt(env, privKey, now)
	if err != nil {
		switch {
		case errors.Is(err, e2ee.ErrTimestampSkew):
			setAccessLogReason(r, "timestamp out of window")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "message timestamp out of allowed window"})
		case errors.Is(err, e2ee.ErrInvalidMessageID):
			setAccessLogReason(r, "invalid msg_id")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid msg_id in decrypted payload"})
		default:
			setAccessLogReason(r, "E2EE decryption failed")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "decryption failed"})
		}
		return
	}

	fresh, err := s.store.RecordE2EENonce(payload.MsgID, now, e2ee.NonceRetention)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	if !fresh {
		setAccessLogReason(r, "replayed message id")
		writeJSON(w, http.StatusConflict, map[string]string{"error": "replayed message id"})
		return
	}

	s.store.TouchE2EEKey(env.KeyID)

	if strings.TrimSpace(payload.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "field 'text' is required"})
		return
	}

	keyID := key.ID
	job, err := s.pipeline.Submit(pipeline.SubmitRequest{
		APIKeyID:    &keyID,
		SourceLabel: key.Name,
		Text:        payload.Text,
		Model:       payload.Model,
		Voice:       payload.Voice,
		AutoPlay:    payload.AutoPlay,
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

	// Return minimal metadata only; never echo decrypted text/model/voice back across the network.
	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id": job.ID,
		"status": job.Status,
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
