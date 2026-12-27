package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tts-adapter/internal/e2ee"
	"tts-adapter/internal/embedded"
	"tts-adapter/internal/irodori"
	"tts-adapter/internal/pipeline"
	"tts-adapter/internal/store"
	"tts-adapter/internal/webui"
)

const adminRequestedWithHeader = "X-Requested-With"
const adminRequestedWithValue = "tts-adapter"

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

	// E2EE Encryption Keys
	mux.HandleFunc("GET /admin/api/e2ee/keys", s.handleAdminListE2EEKeys)
	mux.HandleFunc("POST /admin/api/e2ee/keys/rotate", s.handleAdminRotateE2EEKey)
	mux.HandleFunc("POST /admin/api/e2ee/keys/{kid}/revoke", s.handleAdminRevokeE2EEKey)
	mux.HandleFunc("DELETE /admin/api/e2ee/keys/{kid}", s.handleAdminDeleteE2EEKey)

	// Settings & irodori health
	mux.HandleFunc("GET /admin/api/settings", s.handleAdminGetSettings)
	mux.HandleFunc("PUT /admin/api/settings", s.handleAdminUpdateSettings)
	mux.HandleFunc("GET /admin/api/irodori/health", s.handleAdminIrodoriHealth)

	// Embedded ngrok tunnel (standard external access)
	mux.HandleFunc("GET /admin/api/ngrok", s.handleAdminGetNgrok)
	mux.HandleFunc("PUT /admin/api/ngrok", s.handleAdminUpdateNgrok)
	mux.HandleFunc("POST /admin/api/ngrok/disconnect", s.handleAdminDisconnectNgrok)

	// Outbound Relay (Cloudflare Workers - advanced self-hosted)
	mux.HandleFunc("GET /admin/api/relay", s.handleAdminGetRelay)
	mux.HandleFunc("PUT /admin/api/relay", s.handleAdminUpdateRelay)
	mux.HandleFunc("POST /admin/api/relay/disconnect", s.handleAdminDisconnectRelay)
	mux.HandleFunc("POST /admin/api/relay/generate-token", s.handleAdminGenerateRelayToken)

	// Embedded engine, models, voices, and logs
	mux.HandleFunc("GET /admin/api/embedded/status", s.handleEmbeddedStatus)
	mux.HandleFunc("POST /admin/api/embedded/start", s.handleEmbeddedStart)
	mux.HandleFunc("POST /admin/api/embedded/stop", s.handleEmbeddedStop)
	mux.HandleFunc("POST /admin/api/embedded/models/pull", s.handleEmbeddedPullModel)
	mux.HandleFunc("POST /admin/api/embedded/models/cancel", s.handleEmbeddedCancelPull)
	mux.HandleFunc("DELETE /admin/api/embedded/models/{id}", s.handleEmbeddedDeleteModel)
	mux.HandleFunc("GET /admin/api/embedded/logs", s.handleEmbeddedLogs)
	mux.HandleFunc("DELETE /admin/api/embedded/logs", s.handleEmbeddedClearLogs)
	mux.HandleFunc("GET /admin/api/embedded/voices", s.handleEmbeddedListVoices)
	mux.HandleFunc("POST /admin/api/embedded/voices/import", s.handleEmbeddedImportVoice)
	mux.HandleFunc("POST /admin/api/embedded/voices/upload", s.handleEmbeddedUploadVoice)
	mux.HandleFunc("POST /admin/api/embedded/voices/generate", s.handleEmbeddedGenerateVoice)
	mux.HandleFunc("DELETE /admin/api/embedded/voices/{name}", s.handleEmbeddedDeleteVoice)

	// Access Logs (external public API traffic monitoring)
	mux.HandleFunc("GET /admin/api/access-logs", s.handleAdminListAccessLogs)
	mux.HandleFunc("DELETE /admin/api/access-logs", s.handleAdminClearAccessLogs)

	// SSE stream
	mux.HandleFunc("GET /admin/api/events", s.handleAdminEvents)

	// Embedded Web UI static files
	mux.Handle("GET /", http.FileServer(http.FS(webui.StaticFS())))

	return s.adminSecurityMiddleware(mux)
}

// adminSecurityMiddleware defends the local Admin UI/API against DNS rebinding and CSRF.
func (s *Servers) adminSecurityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")

		// 1. Host header validation (DNS Rebinding protection)
		if !s.isAllowedAdminHost(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden host"})
			return
		}

		// 2. Cross-site fetch protection on /admin/api/* (including GET audio/JSON/SSE)
		if strings.HasPrefix(r.URL.Path, "/admin/api/") {
			if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
				if sfs != "same-origin" && sfs != "none" {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request blocked"})
					return
				}
			}
		}

		// 3. CSRF protection for state-changing requests
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
				if sfs != "same-origin" && sfs != "none" {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request blocked"})
					return
				}
			}
			if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
				u, err := url.Parse(origin)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "origin mismatch"})
					return
				}
			}
			if r.Header.Get(adminRequestedWithHeader) != adminRequestedWithValue {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing required request header"})
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Servers) isAllowedAdminHost(reqHost string) bool {
	reqHost = strings.TrimSpace(reqHost)
	if reqHost == "" {
		return false
	}
	host, port, err := net.SplitHostPort(reqHost)
	if err != nil {
		host = strings.Trim(reqHost, "[]")
		port = ""
	}
	hostLower := strings.ToLower(host)

	bindHost, bindPort, _ := net.SplitHostPort(s.adminAddr)
	bindHostLower := strings.ToLower(bindHost)

	hostOK := hostLower == "127.0.0.1" || hostLower == "localhost" || hostLower == "::1"
	if !hostOK && bindHostLower != "" && bindHostLower != "0.0.0.0" && bindHostLower != "::" {
		hostOK = hostLower == bindHostLower
	}
	if !hostOK {
		return false
	}
	if bindPort != "" && bindPort != "0" {
		if port == "" {
			if bindPort != "80" {
				return false
			}
		} else if port != bindPort {
			return false
		}
	}
	return true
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

func sanitizeFilename(name string) string {
	base := filepath.Base(name)
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "audio"
	}
	return b.String()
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
	fullPath, err := s.store.SafeResolveAudioPath(job.AudioPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := os.Stat(fullPath); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.wav"`, sanitizeFilename(job.ID)))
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
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		case errors.Is(err, pipeline.ErrQueueFull):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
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

type adminSpeakRequestBody struct {
	Text     string `json:"text"`
	Model    string `json:"model"`
	Voice    string `json:"voice"`
	AutoPlay *bool  `json:"auto_play"`
}

func (s *Servers) handleAdminTestSpeak(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body adminSpeakRequestBody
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
		switch {
		case errors.Is(err, pipeline.ErrTextRequired), errors.Is(err, pipeline.ErrTextTooLong):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, pipeline.ErrQueueFull):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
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
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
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
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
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
	if s.relay != nil {
		s.relay.NotifyAPIKeysChanged()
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
	if s.relay != nil {
		s.relay.NotifyAPIKeysChanged()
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
	if s.relay != nil {
		s.relay.NotifyAPIKeysChanged()
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}

func (s *Servers) handleAdminListE2EEKeys(w http.ResponseWriter, _ *http.Request) {
	keys, err := s.store.ListE2EEKeys()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"protocol_version": e2ee.ProtocolVersion,
		"alg":              e2ee.Algorithm,
		"items":            keys,
	})
}

func (s *Servers) handleAdminRotateE2EEKey(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var body struct {
		Label string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	created, err := s.store.RotateE2EEKey(body.Label)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Servers) handleAdminRevokeE2EEKey(w http.ResponseWriter, r *http.Request) {
	kid := r.PathValue("kid")
	if err := s.store.RevokeE2EEKey(kid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "encryption key not found or already revoked"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"revoked": kid})
}

func (s *Servers) handleAdminDeleteE2EEKey(w http.ResponseWriter, r *http.Request) {
	kid := r.PathValue("kid")
	if err := s.store.DeleteE2EEKey(kid); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "encryption key not found"})
		case errors.Is(err, store.ErrE2EEKeyNotRevoked):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": kid})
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
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	prevCfg, _ := s.store.GetSettings()

	var body store.Settings
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(body.IrodoriBaseURL) != "" {
		if err := irodori.ValidateBaseURL(body.IrodoriBaseURL); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	saved, err := s.store.SaveSettings(body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.pipeline.Player().SetVolume(saved.Volume)
	s.pipeline.Player().SetMuted(saved.Muted)
	s.broker.Publish("settings_updated", saved)

	// Sync embedded engine lifecycle when switching modes or updating embedded runtime options.
	if s.embedded != nil {
		if prevCfg.BackendMode == store.BackendModeEmbedded && saved.BackendMode == store.BackendModeExternal {
			go func() {
				_ = s.embedded.Stop()
			}()
		} else if saved.BackendMode == store.BackendModeEmbedded {
			st := s.embedded.Status()
			optsChanged := prevCfg.DefaultModel != saved.DefaultModel ||
				prevCfg.EmbeddedThreads != saved.EmbeddedThreads ||
				prevCfg.EmbeddedPrecision != saved.EmbeddedPrecision ||
				prevCfg.EmbeddedLowMemory != saved.EmbeddedLowMemory ||
				prevCfg.EmbeddedCodecDecoder != saved.EmbeddedCodecDecoder
			if st.State == embedded.StateRunning && optsChanged && embedded.IsModelDownloaded(s.embedded.ModelsDir(), saved.DefaultModel) {
				go func(cfg store.Settings) {
					_ = s.embedded.Start(context.Background(), embeddedStartOptsFromSettings(cfg))
				}(saved)
			}
		}
	}

	writeJSON(w, http.StatusOK, saved)
}

func (s *Servers) handleAdminIrodoriHealth(w http.ResponseWriter, r *http.Request) {
	baseURL := strings.TrimSpace(r.URL.Query().Get("base_url"))
	if baseURL != "" {
		if err := irodori.ValidateBaseURL(baseURL); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res := s.irodori.CheckHealth(r.Context(), baseURL)
		writeJSON(w, http.StatusOK, res)
		return
	}

	cfg, _ := s.store.GetSettings()
	if cfg.BackendMode == store.BackendModeEmbedded {
		if s.embedded == nil {
			writeJSON(w, http.StatusOK, irodori.HealthResult{
				Reachable: false,
				Detail:    "内蔵エンジンが初期化されていません",
			})
			return
		}
		if embURL, embKey, ok := s.embedded.Endpoint(); ok {
			res := s.irodori.CheckHealthWithKey(r.Context(), embURL, embKey)
			writeJSON(w, http.StatusOK, res)
			return
		}
		st := s.embedded.Status()
		detail := "内蔵エンジンは停止中です"
		switch st.State {
		case embedded.StateStarting:
			detail = "内蔵エンジンを起動中（モデル読込中）..."
		case embedded.StateError:
			if st.LastError != "" {
				detail = st.LastError
			} else {
				detail = "内蔵エンジンでエラーが発生しました"
			}
		}
		writeJSON(w, http.StatusOK, irodori.HealthResult{
			Reachable: false,
			Detail:    detail,
		})
		return
	}

	res := s.irodori.CheckHealth(r.Context(), cfg.IrodoriBaseURL)
	writeJSON(w, http.StatusOK, res)
}

func (s *Servers) handleAdminListAccessLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, summary := s.accessLogs.List(q.Get("filter"), q.Get("via"), q.Get("q"))
	writeJSON(w, http.StatusOK, map[string]any{
		"items":   items,
		"summary": summary,
		"max":     maxAccessLogEntries,
	})
}

func (s *Servers) handleAdminClearAccessLogs(w http.ResponseWriter, _ *http.Request) {
	s.accessLogs.Clear()
	writeJSON(w, http.StatusOK, map[string]bool{"cleared": true})
}

func (s *Servers) handleAdminEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	// Clear connection deadlines for long-lived SSE stream.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.broker.Subscribe()
	defer unsub()

	// Send initial player state and embedded engine status
	if initData, err := json.Marshal(map[string]any{
		"type":    "player_state",
		"payload": s.pipeline.Player().State(),
	}); err == nil {
		fmt.Fprintf(w, "data: %s\n\n", initData)
		flusher.Flush()
	}
	if s.embedded != nil {
		if embData, err := json.Marshal(map[string]any{
			"type":    "embedded_status",
			"payload": s.embedded.Status(),
		}); err == nil {
			fmt.Fprintf(w, "data: %s\n\n", embData)
			flusher.Flush()
		}
	}
	if s.ngrok != nil {
		if ngrokData, err := json.Marshal(map[string]any{
			"type":    "ngrok_status",
			"payload": s.ngrok.Status(),
		}); err == nil {
			fmt.Fprintf(w, "data: %s\n\n", ngrokData)
			flusher.Flush()
		}
	}
	if s.relay != nil {
		if relayData, err := json.Marshal(map[string]any{
			"type":    "relay_status",
			"payload": s.relay.Status(),
		}); err == nil {
			fmt.Fprintf(w, "data: %s\n\n", relayData)
			flusher.Flush()
		}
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
