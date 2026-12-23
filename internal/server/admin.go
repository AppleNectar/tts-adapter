package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"tts-adapter/internal/pipeline"
	"tts-adapter/internal/store"
	"tts-adapter/internal/webui"
)

func (s *Servers) adminHandler() http.Handler {
	mux := http.NewServeMux()

	// History / Jobs
	mux.HandleFunc("GET /admin/api/info", s.handleAdminInfo)
	mux.HandleFunc("GET /admin/api/history", s.handleAdminListHistory)
	mux.HandleFunc("GET /admin/api/history/{id}/audio", s.handleAdminGetAudio)
	mux.HandleFunc("POST /admin/api/history/{id}/play", s.handleAdminReplay)
	mux.HandleFunc("POST /admin/api/history/{id}/retry", s.handleAdminRetry)
	mux.HandleFunc("DELETE /admin/api/history/{id}", s.handleAdminDeleteJob)
	mux.HandleFunc("POST /admin/api/speak", s.handleAdminTestSpeak)

	// Player controls
	mux.HandleFunc("GET /admin/api/player", s.handleAdminPlayerState)
	mux.HandleFunc("POST /admin/api/player/pause", s.handleAdminPlayerPause)
	mux.HandleFunc("POST /admin/api/player/resume", s.handleAdminPlayerResume)
	mux.HandleFunc("POST /admin/api/player/skip", s.handleAdminPlayerSkip)
	mux.HandleFunc("POST /admin/api/player/stop", s.handleAdminPlayerStop)
	mux.HandleFunc("PUT /admin/api/player/config", s.handleAdminPlayerConfig)

	// API Keys
	mux.HandleFunc("GET /admin/api/keys", s.handleAdminListKeys)
	mux.HandleFunc("POST /admin/api/keys", s.handleAdminCreateKey)
	mux.HandleFunc("POST /admin/api/keys/{id}/revoke", s.handleAdminRevokeKey)
	mux.HandleFunc("DELETE /admin/api/keys/{id}", s.handleAdminDeleteKey)

	// Settings & irodori health
	mux.HandleFunc("GET /admin/api/settings", s.handleAdminGetSettings)
	mux.HandleFunc("PUT /admin/api/settings", s.handleAdminUpdateSettings)
	mux.HandleFunc("GET /admin/api/irodori/health", s.handleAdminIrodoriHealth)

	// SSE stream
	mux.HandleFunc("GET /admin/api/events", s.handleAdminEvents)

	// Embedded Web UI static files
	mux.Handle("GET /", http.FileServer(http.FS(webui.StaticFS())))

	return mux
}

func (s *Servers) handleAdminInfo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"public_addr": s.publicAddr,
		"admin_addr":  s.adminAddr,
	})
}

func (s *Servers) handleAdminListHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))

	jobs, total, err := s.store.ListJobs(store.JobFilter{
		Query:  q.Get("q"),
		Status: q.Get("status"),
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": jobs,
		"total": total,
	})
}

func (s *Servers) handleAdminGetAudio(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, err := s.store.GetJob(id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil || job.AudioPath == "" {
		http.NotFound(w, r)
		return
	}
	fullPath := s.store.ResolveAudioPath(job.AudioPath)
	if _, err := os.Stat(fullPath); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.wav"`, job.ID))
	}
	http.ServeFile(w, r, fullPath)
}

func (s *Servers) handleAdminReplay(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.pipeline.ReplayJob(id); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "enqueued"})
}

func (s *Servers) handleAdminRetry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, err := s.pipeline.RetryJob(id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Servers) handleAdminDeleteJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteJob(id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.broker.Publish("job_deleted", map[string]string{"id": id})
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

func (s *Servers) handleAdminTestSpeak(w http.ResponseWriter, r *http.Request) {
	var body speakRequestBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "text is required"})
		return
	}
	job, err := s.pipeline.Submit(pipeline.SubmitRequest{
		SourceLabel: "Admin UI",
		Text:        body.Text,
		Model:       body.Model,
		Voice:       body.Voice,
		AutoPlay:    body.AutoPlay,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Servers) handleAdminPlayerState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.pipeline.Player().State())
}

func (s *Servers) handleAdminPlayerPause(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.pipeline.Player().Pause())
}

func (s *Servers) handleAdminPlayerResume(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.pipeline.Player().Resume())
}

func (s *Servers) handleAdminPlayerSkip(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.pipeline.Player().Skip())
}

func (s *Servers) handleAdminPlayerStop(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.pipeline.Player().StopAll())
}

func (s *Servers) handleAdminPlayerConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Volume   *float64 `json:"volume"`
		Muted    *bool    `json:"muted"`
		AutoPlay *bool    `json:"auto_play"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	cfg, err := s.store.GetSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if body.Volume != nil {
		cfg.Volume = *body.Volume
		s.pipeline.Player().SetVolume(cfg.Volume)
	}
	if body.Muted != nil {
		cfg.Muted = *body.Muted
		s.pipeline.Player().SetMuted(cfg.Muted)
	}
	if body.AutoPlay != nil {
		cfg.AutoPlay = *body.AutoPlay
	}
	saved, err := s.store.SaveSettings(cfg)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.broker.Publish("settings_updated", saved)
	writeJSON(w, http.StatusOK, map[string]any{
		"player":   s.pipeline.Player().State(),
		"settings": saved,
	})
}

func (s *Servers) handleAdminListKeys(w http.ResponseWriter, _ *http.Request) {
	keys, err := s.store.ListAPIKeys()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": keys})
}

func (s *Servers) handleAdminCreateKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	created, err := s.store.CreateAPIKey(body.Name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Servers) handleAdminRevokeKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.RevokeAPIKey(id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "key not found or already revoked"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"revoked": id})
}

func (s *Servers) handleAdminDeleteKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteAPIKey(id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "key not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

func (s *Servers) handleAdminGetSettings(w http.ResponseWriter, _ *http.Request) {
	cfg, err := s.store.GetSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Servers) handleAdminUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var body store.Settings
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	saved, err := s.store.SaveSettings(body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.pipeline.Player().SetVolume(saved.Volume)
	s.pipeline.Player().SetMuted(saved.Muted)
	s.broker.Publish("settings_updated", saved)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Servers) handleAdminIrodoriHealth(w http.ResponseWriter, r *http.Request) {
	baseURL := strings.TrimSpace(r.URL.Query().Get("base_url"))
	if baseURL == "" {
		cfg, _ := s.store.GetSettings()
		baseURL = cfg.IrodoriBaseURL
	}
	res := s.irodori.CheckHealth(r.Context(), baseURL)
	writeJSON(w, http.StatusOK, res)
}

func (s *Servers) handleAdminEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.broker.Subscribe()
	defer unsub()

	// Send initial player state
	if initData, err := json.Marshal(map[string]any{
		"type":    "player_state",
		"payload": s.pipeline.Player().State(),
	}); err == nil {
		fmt.Fprintf(w, "data: %s\n\n", initData)
		flusher.Flush()
	}

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg, open := <-ch:
			if !open {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()
		case <-ticker.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
