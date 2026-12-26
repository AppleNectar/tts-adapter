package pipeline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"tts-adapter/internal/embedded"
	"tts-adapter/internal/events"
	"tts-adapter/internal/irodori"
	"tts-adapter/internal/player"
	"tts-adapter/internal/store"
)

const MaxTextRunes = 4000

var (
	ErrTextRequired    = errors.New("text is required")
	ErrTextTooLong     = fmt.Errorf("text exceeds maximum length of %d characters", MaxTextRunes)
	ErrQueueFull       = errors.New("synthesis queue is full, please try again later")
	ErrJobNotRetryable = errors.New("only failed jobs can be retried")
)

type SubmitRequest struct {
	APIKeyID    *string
	SourceLabel string
	Text        string
	Model       string
	Voice       string
	AutoPlay    *bool
}

type Manager struct {
	store    *store.Store
	irodori  *irodori.Client
	embedded *embedded.Manager
	player   *player.Player
	broker   *events.Broker
	synthCh  chan string
}

func NewManager(st *store.Store, ic *irodori.Client, emb *embedded.Manager, broker *events.Broker) (*Manager, error) {
	cfg, err := st.GetSettings()
	if err != nil {
		return nil, err
	}

	m := &Manager{
		store:    st,
		irodori:  ic,
		embedded: emb,
		broker:   broker,
		synthCh:  make(chan string, 256),
	}

	m.player = player.New(cfg.Volume, cfg.Muted, player.Hooks{
		OnStart: func(jobID string) {
			_ = m.store.MarkJobPlaying(jobID)
			m.publishJob(jobID)
		},
		OnFinish: func(jobID string, completed bool) {
			if completed {
				_ = m.store.MarkJobPlayed(jobID)
			} else {
				if j, err := m.store.GetJob(jobID); err == nil && j.Status == store.StatusPlaying {
					_ = m.store.UpdateJobStatus(jobID, store.StatusReady, "")
				}
			}
			m.publishJob(jobID)
		},
		OnStateChg: func(state player.State) {
			m.broker.Publish("player_state", state)
		},
	})

	return m, nil
}

func (m *Manager) Start(ctx context.Context) {
	m.player.Start(ctx)
	go m.synthLoop(ctx)
}

func (m *Manager) Player() *player.Player {
	return m.player
}

func (m *Manager) Submit(req SubmitRequest) (*store.Job, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, ErrTextRequired
	}
	if utf8.RuneCountInString(text) > MaxTextRunes {
		return nil, ErrTextTooLong
	}

	cfg, err := m.store.GetSettings()
	if err != nil {
		return nil, err
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = cfg.DefaultModel
	}
	voice := strings.TrimSpace(req.Voice)
	if voice == "" {
		voice = cfg.DefaultVoice
	}
	autoPlay := true
	if req.AutoPlay != nil {
		autoPlay = *req.AutoPlay
	}

	job := &store.Job{
		ID:          store.NewID(),
		APIKeyID:    req.APIKeyID,
		SourceLabel: strings.TrimSpace(req.SourceLabel),
		Text:        text,
		Model:       model,
		Voice:       voice,
		AutoPlay:    autoPlay,
		Status:      store.StatusQueued,
	}

	if err := m.store.CreateJob(job); err != nil {
		return nil, err
	}

	if !m.tryEnqueueSynth(job.ID) {
		_ = m.store.DeleteJob(job.ID)
		return nil, ErrQueueFull
	}

	m.broker.Publish("job_created", job)
	return job, nil
}

func (m *Manager) RetryJob(jobID string) (*store.Job, error) {
	job, err := m.store.GetJob(jobID)
	if err != nil {
		return nil, err
	}
	if job.Status != store.StatusFailed {
		return nil, ErrJobNotRetryable
	}
	if err := m.store.UpdateJobStatus(job.ID, store.StatusQueued, ""); err != nil {
		return nil, err
	}
	if !m.tryEnqueueSynth(job.ID) {
		_ = m.store.UpdateJobStatus(job.ID, store.StatusFailed, ErrQueueFull.Error())
		return nil, ErrQueueFull
	}
	job, err = m.store.GetJob(jobID)
	if err != nil {
		return nil, err
	}
	m.broker.Publish("job_updated", job)
	return job, nil
}

func (m *Manager) ReplayJob(jobID string) error {
	job, err := m.store.GetJob(jobID)
	if err != nil {
		return err
	}
	if job.AudioPath == "" {
		return fmt.Errorf("audio file not available for this job")
	}
	fullPath, err := m.store.SafeResolveAudioPath(job.AudioPath)
	if err != nil {
		return fmt.Errorf("invalid audio path: %w", err)
	}
	if _, err := os.Stat(fullPath); err != nil {
		return fmt.Errorf("audio file missing on disk: %w", err)
	}
	m.player.Enqueue(player.Item{
		JobID:     job.ID,
		AudioPath: fullPath,
		Text:      job.Text,
	})
	return nil
}

func (m *Manager) tryEnqueueSynth(jobID string) bool {
	select {
	case m.synthCh <- jobID:
		return true
	default:
		return false
	}
}

func (m *Manager) synthLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case jobID := <-m.synthCh:
			m.processJob(ctx, jobID)
		}
	}
}

func (m *Manager) processJob(ctx context.Context, jobID string) {
	job, err := m.store.GetJob(jobID)
	if err != nil {
		return
	}

	_ = m.store.UpdateJobStatus(jobID, store.StatusSynthesizing, "")
	m.publishJob(jobID)

	cfg, err := m.store.GetSettings()
	if err != nil {
		_ = m.store.UpdateJobStatus(jobID, store.StatusFailed, err.Error())
		m.publishJob(jobID)
		return
	}

	baseURL, apiKey, err := m.resolveBackend(ctx, cfg)
	if err != nil {
		log.Printf("[pipeline] resolve backend failed (job=%s): %v", jobID, err)
		_ = m.store.UpdateJobStatus(jobID, store.StatusFailed, err.Error())
		m.publishJob(jobID)
		return
	}

	audioBytes, err := m.irodori.SynthesizeWithKey(ctx, baseURL, apiKey, irodori.SpeechRequest{
		Model:          job.Model,
		Input:          job.Text,
		Voice:          job.Voice,
		ResponseFormat: "wav",
	})
	if err != nil {
		log.Printf("[pipeline] synthesize failed (job=%s): %v", jobID, err)
		_ = m.store.UpdateJobStatus(jobID, store.StatusFailed, err.Error())
		m.publishJob(jobID)
		return
	}

	dateDir := time.Now().Format("2006-01-02")
	relPath := filepath.ToSlash(filepath.Join(dateDir, jobID+".wav"))
	fullPath, err := m.store.SafeResolveAudioPath(relPath)
	if err != nil {
		_ = m.store.UpdateJobStatus(jobID, store.StatusFailed, fmt.Sprintf("invalid path: %v", err))
		m.publishJob(jobID)
		return
	}

	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		_ = m.store.UpdateJobStatus(jobID, store.StatusFailed, fmt.Sprintf("mkdir: %v", err))
		m.publishJob(jobID)
		return
	}
	if err := os.WriteFile(fullPath, audioBytes, 0o644); err != nil {
		_ = m.store.UpdateJobStatus(jobID, store.StatusFailed, fmt.Sprintf("write audio: %v", err))
		m.publishJob(jobID)
		return
	}

	durationMs, err := player.ProbeWAVDurationMs(fullPath)
	if err != nil {
		log.Printf("[pipeline] probe wav duration warning (job=%s): %v", jobID, err)
	}

	if err := m.store.MarkJobSynthesized(jobID, relPath, durationMs); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Job was deleted while synthesizing; clean up orphaned WAV file.
			_ = os.Remove(fullPath)
			return
		}
		log.Printf("[pipeline] mark synthesized error: %v", err)
	}
	m.publishJob(jobID)

	// Re-fetch latest settings in case auto_play was toggled while synthesizing
	latestCfg, _ := m.store.GetSettings()
	if job.AutoPlay && latestCfg.AutoPlay {
		m.player.Enqueue(player.Item{
			JobID:     jobID,
			AudioPath: fullPath,
			Text:      job.Text,
		})
	}

	if latestCfg.MaxHistory > 0 {
		if deleted, err := m.store.PruneOldJobs(latestCfg.MaxHistory); err == nil && deleted > 0 {
			m.broker.Publish("history_pruned", map[string]int{"deleted": deleted})
		}
	}
}

func (m *Manager) resolveBackend(ctx context.Context, cfg store.Settings) (string, string, error) {
	if cfg.BackendMode != store.BackendModeEmbedded {
		return cfg.IrodoriBaseURL, "", nil
	}
	if m.embedded == nil {
		return "", "", fmt.Errorf("内蔵エンジンが初期化されていません")
	}

	// If the embedded engine is currently starting up (loading model weights), wait briefly.
	deadline := time.Now().Add(90 * time.Second)
	for {
		if baseURL, apiKey, ok := m.embedded.Endpoint(); ok {
			return baseURL, apiKey, nil
		}
		st := m.embedded.Status()
		if st.State != embedded.StateStarting || time.Now().After(deadline) {
			if st.LastError != "" {
				return "", "", fmt.Errorf("内蔵エンジンが起動していません: %s", st.LastError)
			}
			return "", "", fmt.Errorf("内蔵エンジンが停止しています。管理画面の「内蔵エンジン」タブからモデルを取得・起動してください")
		}
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (m *Manager) publishJob(jobID string) {
	if job, err := m.store.GetJob(jobID); err == nil {
		m.broker.Publish("job_updated", job)
	}
}
