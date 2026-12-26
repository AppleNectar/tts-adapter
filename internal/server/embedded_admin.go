package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"tts-adapter/internal/embedded"
	"tts-adapter/internal/store"
)

func embeddedStartOptsFromSettings(cfg store.Settings) embedded.StartOptions {
	return embedded.StartOptions{
		Model:        cfg.DefaultModel,
		Threads:      cfg.EmbeddedThreads,
		Precision:    cfg.EmbeddedPrecision,
		LowMemory:    cfg.EmbeddedLowMemory,
		CodecDecoder: cfg.EmbeddedCodecDecoder,
	}
}

func (s *Servers) requireEmbedded(w http.ResponseWriter) bool {
	if s.embedded == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "embedded engine manager is not available"})
		return false
	}
	return true
}

func (s *Servers) handleEmbeddedStatus(w http.ResponseWriter, _ *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.embedded.Status())
}

func (s *Servers) handleEmbeddedStart(w http.ResponseWriter, r *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

	cfg, _ := s.store.GetSettings()
	opts := embeddedStartOptsFromSettings(cfg)

	var body struct {
		Model        *string `json:"model"`
		Threads      *int    `json:"threads"`
		Precision    *string `json:"precision"`
		LowMemory    *bool   `json:"low_memory"`
		CodecDecoder *string `json:"codec_decoder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Model != nil && strings.TrimSpace(*body.Model) != "" {
		opts.Model = strings.TrimSpace(*body.Model)
	}
	if body.Threads != nil {
		opts.Threads = *body.Threads
	}
	if body.Precision != nil && strings.TrimSpace(*body.Precision) != "" {
		opts.Precision = strings.TrimSpace(*body.Precision)
	}
	if body.LowMemory != nil {
		opts.LowMemory = *body.LowMemory
	}
	if body.CodecDecoder != nil && strings.TrimSpace(*body.CodecDecoder) != "" {
		opts.CodecDecoder = strings.TrimSpace(*body.CodecDecoder)
	}

	if err := s.embedded.Start(context.Background(), opts); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.embedded.Status())
}

func (s *Servers) handleEmbeddedStop(w http.ResponseWriter, _ *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	if err := s.embedded.Stop(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.embedded.Status())
}

func (s *Servers) handleEmbeddedPullModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body struct {
		Model     string `json:"model"`
		AutoStart bool   `json:"auto_start"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	modelID := strings.TrimSpace(body.Model)
	if modelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model is required"})
		return
	}

	var startOpts *embedded.StartOptions
	if body.AutoStart && modelID != "fast-24k" {
		cfg, _ := s.store.GetSettings()
		opts := embeddedStartOptsFromSettings(cfg)
		opts.Model = modelID
		startOpts = &opts
	}

	if err := s.embedded.PullModel(modelID, startOpts); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, s.embedded.Status())
}

func (s *Servers) handleEmbeddedCancelPull(w http.ResponseWriter, _ *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	canceled := s.embedded.CancelPull()
	writeJSON(w, http.StatusOK, map[string]any{
		"canceled": canceled,
		"status":   s.embedded.Status(),
	})
}

func (s *Servers) handleEmbeddedDeleteModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	modelID := strings.TrimSpace(r.PathValue("id"))
	if modelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model id is required"})
		return
	}
	if err := s.embedded.DeleteModel(modelID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.embedded.Status())
}

func (s *Servers) handleEmbeddedLogs(w http.ResponseWriter, _ *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": s.embedded.Logs(),
	})
}

func (s *Servers) handleEmbeddedClearLogs(w http.ResponseWriter, _ *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	s.embedded.ClearLogs()
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (s *Servers) handleEmbeddedListVoices(w http.ResponseWriter, _ *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	voices, err := s.embedded.ListVoices()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": voices})
}

func (s *Servers) handleEmbeddedImportVoice(w http.ResponseWriter, r *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	const maxUpload = 66 << 20 // 66 MB (64 MB GGUF + multipart overhead)
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "アップロードの解析に失敗しました: " + err.Error()})
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	name := strings.TrimSpace(r.FormValue("name"))
	setDefault := r.FormValue("set_default") == "1" || strings.EqualFold(r.FormValue("set_default"), "true")

	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": ".voice.gguf / .gguf ファイルを選択してください"})
		return
	}
	defer file.Close()

	ggufBytes, err := io.ReadAll(io.LimitReader(file, (64<<20)+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ファイルの読み込みに失敗しました"})
		return
	}

	info, err := s.embedded.ImportVoiceGGUF(name, ggufBytes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if setDefault {
		if cfg, err := s.store.GetSettings(); err == nil {
			cfg.DefaultVoice = info.Name
			if saved, err := s.store.SaveSettings(cfg); err == nil {
				s.broker.Publish("settings_updated", saved)
			}
		}
	}

	writeJSON(w, http.StatusCreated, info)
}

func (s *Servers) handleEmbeddedUploadVoice(w http.ResponseWriter, r *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	const maxUpload = 34 << 20 // 34 MB (32 MB WAV + multipart overhead)
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "アップロードの解析に失敗しました: " + err.Error()})
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	name := strings.TrimSpace(r.FormValue("name"))
	preferredModel := strings.TrimSpace(r.FormValue("model"))
	if preferredModel == "" {
		cfg, _ := s.store.GetSettings()
		preferredModel = cfg.DefaultModel
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "WAV ファイルを選択してください"})
		return
	}
	defer file.Close()

	wavBytes, err := io.ReadAll(io.LimitReader(file, (32<<20)+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ファイルの読み込みに失敗しました"})
		return
	}

	info, err := s.embedded.CreateVoiceFromWAV(r.Context(), name, wavBytes, preferredModel)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

func (s *Servers) handleEmbeddedGenerateVoice(w http.ResponseWriter, r *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body struct {
		Name         string `json:"name"`
		Model        string `json:"model"`
		VoiceCaption string `json:"voice_caption"`
		SampleText   string `json:"sample_text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	model := strings.TrimSpace(body.Model)
	if model == "" {
		cfg, _ := s.store.GetSettings()
		model = cfg.DefaultModel
	}
	info, err := s.embedded.CreateSampleVoice(r.Context(), body.Name, model, body.VoiceCaption, body.SampleText)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

func (s *Servers) handleEmbeddedDeleteVoice(w http.ResponseWriter, r *http.Request) {
	if !s.requireEmbedded(w) {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if err := s.embedded.DeleteVoice(name); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "指定されたボイスが見つかりません"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}
