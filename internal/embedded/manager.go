package embedded

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tts-adapter/internal/events"
)

const (
	StateStopped  = "stopped"
	StateStarting = "starting"
	StateRunning  = "running"
	StateError    = "error"

	maxVoiceWAVBytes  = 32 * 1024 * 1024 // 32 MB
	maxVoiceGGUFBytes = 64 * 1024 * 1024 // 64 MB
)

var (
	listeningRegex = regexp.MustCompile(`listening on\s+([^\s:]+):(\d+)`)
	voiceNameRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)
)

// StartOptions controls how the embedded irodori-cpu-windows serve process is launched.
type StartOptions struct {
	Model        string `json:"model"`
	Threads      int    `json:"threads"`
	Precision    string `json:"precision"`
	LowMemory    bool   `json:"low_memory"`
	CodecDecoder string `json:"codec_decoder"`
}

// PullStatus tracks an active or recently finished model download.
type PullStatus struct {
	Active           bool    `json:"active"`
	Model            string  `json:"model"`
	DownloadedBytes  int64   `json:"downloaded_bytes"`
	TotalBytes       int64   `json:"total_bytes"`
	Percent          float64 `json:"percent"`
	SpeedBytesPerSec float64 `json:"speed_bytes_per_sec"`
	Phase            string  `json:"phase"` // "idle", "downloading", "verifying", "done", "canceled", "error"
	Error            string  `json:"error,omitempty"`
}

// VoiceInfo describes a registered voice file under data/voices.
type VoiceInfo struct {
	Name      string `json:"name"`      // Short voice ID registered via --add-voice
	FileName  string `json:"file_name"` // e.g. myvoice.voice.gguf
	SizeBytes int64  `json:"size_bytes"`
	UpdatedAt string `json:"updated_at"`
}

// Status is a snapshot of the embedded engine state returned to the Admin UI.
type Status struct {
	State           string        `json:"state"`
	BaseURL         string        `json:"base_url,omitempty"`
	BinaryEmbedded  bool          `json:"binary_embedded"`
	BinaryVersion   string        `json:"binary_version,omitempty"`
	ModelsDir       string        `json:"models_dir"`
	VoicesDir       string        `json:"voices_dir"`
	ActiveOptions   StartOptions  `json:"active_options"`
	StartedAt       string        `json:"started_at,omitempty"`
	LastError       string        `json:"last_error,omitempty"`
	VoiceBusy       bool          `json:"voice_busy"`
	Pull            PullStatus    `json:"pull"`
	Models          []ModelStatus `json:"models"`
	Voices          []VoiceInfo   `json:"voices"`
}

// Manager supervises the embedded irodori-cpu-windows binary, model pulls, and voice files.
type Manager struct {
	binDir    string
	modelsDir string
	voicesDir string
	broker    *events.Broker
	logs      *logBuffer

	lifecycleMu sync.Mutex

	mu            sync.Mutex
	state         string
	baseURL       string
	apiKey        string
	activeOpts    StartOptions
	startedAt     time.Time
	lastError     string
	binaryVersion string

	cmd      *exec.Cmd
	guard    *procGuard
	stopping bool

	pullMu     sync.Mutex
	pullStatus PullStatus
	pullCancel context.CancelFunc
	pullGuard  *procGuard

	voiceMu   sync.Mutex
	voiceBusy bool
}

func NewManager(dataDir string, broker *events.Broker) (*Manager, error) {
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data dir: %w", err)
	}
	binDir := filepath.Join(absData, "bin")
	modelsDir := filepath.Join(absData, "models")
	voicesDir := filepath.Join(absData, "voices")
	for _, dir := range []string{binDir, modelsDir, voicesDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create dir %s: %w", dir, err)
		}
	}

	m := &Manager{
		binDir:    binDir,
		modelsDir: modelsDir,
		voicesDir: voicesDir,
		broker:    broker,
		state:     StateStopped,
		pullStatus: PullStatus{
			Phase: "idle",
		},
	}
	if meta, ok := GetPayloadMeta(); ok {
		m.binaryVersion = meta.Version
	}
	m.logs = newLogBuffer(400, func(entry LogEntry) {
		if m.broker != nil {
			m.broker.Publish("embedded_log", entry)
		}
	})
	return m, nil
}

func (m *Manager) ModelsDir() string { return m.modelsDir }
func (m *Manager) VoicesDir() string { return m.voicesDir }

func (m *Manager) Logs() []LogEntry {
	return m.logs.List()
}

func (m *Manager) ClearLogs() {
	m.logs.Clear()
}

// Endpoint returns the running embedded server URL and its per-session API key.
func (m *Manager) Endpoint() (baseURL string, apiKey string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != StateRunning || m.baseURL == "" {
		return "", "", false
	}
	return m.baseURL, m.apiKey, true
}

// Status returns a full snapshot of the embedded engine, models, pull progress, and voices.
func (m *Manager) Status() Status {
	m.mu.Lock()
	st := Status{
		State:          m.state,
		BaseURL:        m.baseURL,
		BinaryEmbedded: HasEmbeddedBinary(),
		BinaryVersion:  m.binaryVersion,
		ModelsDir:      m.modelsDir,
		VoicesDir:      m.voicesDir,
		ActiveOptions:  m.activeOpts,
		LastError:      m.lastError,
	}
	if !m.startedAt.IsZero() && m.state == StateRunning {
		st.StartedAt = m.startedAt.UTC().Format(time.RFC3339)
	}
	m.mu.Unlock()

	m.pullMu.Lock()
	st.Pull = m.pullStatus
	m.pullMu.Unlock()

	m.voiceMu.Lock()
	st.VoiceBusy = m.voiceBusy
	m.voiceMu.Unlock()

	st.Models = InspectModels(m.modelsDir)
	st.Voices, _ = m.ListVoices()
	return st
}

func (m *Manager) publishStatus() {
	if m.broker != nil {
		m.broker.Publish("embedded_status", m.Status())
	}
}

func (m *Manager) publishPull() {
	if m.broker == nil {
		return
	}
	m.pullMu.Lock()
	ps := m.pullStatus
	m.pullMu.Unlock()
	m.broker.Publish("embedded_pull", ps)
}

func normalizeStartOptions(opts StartOptions) StartOptions {
	opts.Model = strings.TrimSpace(opts.Model)
	if opts.Model == "" {
		opts.Model = "irodori-tts-v5-mf"
	}
	if opts.Threads < 0 {
		opts.Threads = 0
	}
	if opts.Threads > 64 {
		opts.Threads = 64
	}
	opts.Precision = strings.TrimSpace(opts.Precision)
	switch opts.Precision {
	case "int8", "bf16", "f32":
	default:
		opts.Precision = "int8"
	}
	opts.CodecDecoder = strings.TrimSpace(opts.CodecDecoder)
	switch opts.CodecDecoder {
	case "", "original", "fast-24k", "w768-48k", "w384-48k":
	default:
		opts.CodecDecoder = "original"
	}
	if opts.CodecDecoder == "" {
		opts.CodecDecoder = "original"
	}
	// Restrict PDD-only decoders on non-PDD models to prevent startup failure.
	if opts.CodecDecoder == "w768-48k" || opts.CodecDecoder == "w384-48k" {
		if entry, ok := FindCatalogEntry(opts.Model); ok && !entry.SupportsPDD {
			opts.CodecDecoder = "original"
		}
	}
	return opts
}

func (m *Manager) envWithModelDir(extra ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra)+1)
	for _, kv := range os.Environ() {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "SPEECH_MODEL_DIR=") || strings.HasPrefix(upper, "IRODORI_CPU_API_KEY=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "SPEECH_MODEL_DIR="+m.modelsDir)
	env = append(env, extra...)
	return env
}

func generateSessionAPIKey() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return "emb_" + hex.EncodeToString(b[:])
}

// Start extracts the embedded binary if needed and starts `irodori-cpu-windows.exe serve`.
// It requires the requested model (and fast-24k decoder if selected) to be downloaded first.
func (m *Manager) Start(ctx context.Context, rawOpts StartOptions) error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	opts := normalizeStartOptions(rawOpts)

	entry, ok := FindCatalogEntry(opts.Model)
	if !ok || entry.Kind != "model" {
		err := fmt.Errorf("未対応または不正なモデルIDです: %s", opts.Model)
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		m.publishStatus()
		return err
	}
	opts.Model = entry.ID

	if !IsModelDownloaded(m.modelsDir, opts.Model) {
		err := fmt.Errorf("モデル '%s' が未ダウンロードです。先にモデルを取得してください", opts.Model)
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		m.publishStatus()
		return err
	}
	if opts.CodecDecoder == "fast-24k" && !IsModelDownloaded(m.modelsDir, "fast-24k") {
		err := fmt.Errorf("Fast Decoder ('fast-24k') が未ダウンロードです。先に取得するか original に切り替えてください")
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		m.publishStatus()
		return err
	}

	// Stop any existing server first.
	if err := m.stopLocked(); err != nil {
		return err
	}

	binPath, meta, err := ExtractBinary(m.binDir)
	if err != nil {
		m.mu.Lock()
		m.state = StateError
		m.lastError = err.Error()
		m.mu.Unlock()
		m.logs.Add("system", "バイナリ展開エラー: "+err.Error())
		m.publishStatus()
		return err
	}

	voices, _ := m.ListVoices()
	args := []string{
		"serve", opts.Model,
		"--host", "127.0.0.1",
		"--port", "0",
		"--voices-dir", m.voicesDir,
		"--precision", opts.Precision,
	}
	if opts.Threads > 0 {
		args = append(args, "--threads", strconv.Itoa(opts.Threads))
	}
	if opts.LowMemory {
		args = append(args, "--low-memory")
	}
	if opts.CodecDecoder != "" && opts.CodecDecoder != "original" {
		args = append(args, "--codec-decoder", opts.CodecDecoder)
	}
	for _, v := range voices {
		if safeName, verr := ValidateVoiceName(v.Name); verr == nil {
			args = append(args, "--add-voice", fmt.Sprintf("%s=%s", safeName, filepath.Join(m.voicesDir, v.FileName)))
		}
	}

	sessionKey := generateSessionAPIKey()

	cmd := exec.Command(binPath, args...)
	cmd.Dir = m.modelsDir
	cmd.Env = m.envWithModelDir("IRODORI_CPU_API_KEY=" + sessionKey)
	configureHiddenCommand(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("stderr pipe: %w", err)
	}

	m.mu.Lock()
	m.state = StateStarting
	m.baseURL = ""
	m.apiKey = sessionKey
	m.activeOpts = opts
	m.lastError = ""
	m.stopping = false
	if meta.Version != "" {
		m.binaryVersion = meta.Version
	}
	m.mu.Unlock()
	m.logs.Add("system", fmt.Sprintf("内蔵エンジンを起動します: model=%s precision=%s decoder=%s low_memory=%v voices=%d",
		opts.Model, opts.Precision, opts.CodecDecoder, opts.LowMemory, len(voices)))
	m.publishStatus()

	if err := cmd.Start(); err != nil {
		m.mu.Lock()
		m.state = StateError
		m.lastError = fmt.Sprintf("起動に失敗: %v", err)
		m.mu.Unlock()
		m.logs.Add("system", "起動エラー: "+err.Error())
		m.publishStatus()
		return err
	}

	guard, guardErr := attachProcessGuard(cmd)
	if guardErr != nil {
		m.logs.Add("system", "警告: Job Object への紐付けに失敗しました: "+guardErr.Error())
	}

	m.mu.Lock()
	m.cmd = cmd
	m.guard = guard
	m.mu.Unlock()

	portCh := make(chan string, 1)
	onLine := func(line string) {
		if matches := listeningRegex.FindStringSubmatch(line); len(matches) == 3 {
			select {
			case portCh <- matches[2]:
			default:
			}
		}
	}

	go streamLogs(stdout, "server", m.logs, onLine)
	go streamLogs(stderr, "server", m.logs, onLine)

	waitDone := make(chan error, 1)
	go func() {
		waitErr := cmd.Wait()
		waitDone <- waitErr

		m.mu.Lock()
		isCurrent := m.cmd == cmd
		wasStopping := m.stopping
		if isCurrent {
			if m.guard != nil {
				m.guard.Close()
				m.guard = nil
			}
			m.cmd = nil
			m.baseURL = ""
			m.apiKey = ""
			m.startedAt = time.Time{}
			if wasStopping {
				m.state = StateStopped
				m.lastError = ""
			} else {
				m.state = StateError
				if waitErr != nil {
					m.lastError = fmt.Sprintf("内蔵エンジンが予期せず終了しました: %v", waitErr)
				} else {
					m.lastError = "内蔵エンジンが予期せず終了しました"
				}
			}
		}
		m.mu.Unlock()

		if isCurrent {
			if wasStopping {
				m.logs.Add("system", "内蔵エンジンを停止しました")
			} else {
				m.logs.Add("system", fmt.Sprintf("内蔵エンジンが異常終了しました: %v", waitErr))
			}
			m.publishStatus()
		}
	}()

	startCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()

	var boundPort string
	select {
	case boundPort = <-portCh:
	case waitErr := <-waitDone:
		return fmt.Errorf("内蔵エンジンの起動中にプロセスが終了しました: %v", waitErr)
	case <-startCtx.Done():
		_ = m.stopLocked()
		return fmt.Errorf("内蔵エンジンの起動がタイムアウトしました: %w", startCtx.Err())
	}

	baseURL := fmt.Sprintf("http://127.0.0.1:%s", boundPort)
	if err := waitForHealth(startCtx, baseURL, sessionKey); err != nil {
		_ = m.stopLocked()
		return fmt.Errorf("内蔵エンジンのヘルスチェックに失敗: %w", err)
	}

	m.mu.Lock()
	if m.cmd == cmd && !m.stopping {
		m.state = StateRunning
		m.baseURL = baseURL
		m.startedAt = time.Now()
		m.lastError = ""
	}
	m.mu.Unlock()

	m.logs.Add("system", fmt.Sprintf("内蔵エンジンの準備が完了しました (%s)", baseURL))
	m.publishStatus()
	return nil
}

func waitForHealth(ctx context.Context, baseURL, apiKey string) error {
	client := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/health", nil)
		if err != nil {
			return err
		}
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Stop terminates the running embedded server cleanly.
func (m *Manager) Stop() error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	return m.stopLocked()
}

func (m *Manager) stopLocked() error {
	m.mu.Lock()
	cmd := m.cmd
	guard := m.guard
	if cmd == nil {
		m.state = StateStopped
		m.baseURL = ""
		m.apiKey = ""
		m.mu.Unlock()
		return nil
	}
	m.stopping = true
	m.mu.Unlock()

	if guard != nil {
		guard.Terminate()
	} else if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}

	// Wait briefly for the monitor goroutine to clean up state.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		stillSame := m.cmd == cmd
		m.mu.Unlock()
		if !stillSame {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	return nil
}

// Shutdown stops any running server and cancels any in-flight model download.
func (m *Manager) Shutdown() {
	m.CancelPull()
	_ = m.Stop()
}

// PullModel downloads a catalog model (or fast-24k) asynchronously using `irodori-cpu-windows.exe pull`.
// If autoStart is non-nil, the embedded engine is automatically started once the download completes.
func (m *Manager) PullModel(modelID string, autoStart *StartOptions) error {
	entry, ok := FindCatalogEntry(modelID)
	if !ok {
		return fmt.Errorf("未対応のモデルIDです: %s", modelID)
	}

	binPath, meta, err := ExtractBinary(m.binDir)
	if err != nil {
		return err
	}
	if meta.Version != "" {
		m.mu.Lock()
		m.binaryVersion = meta.Version
		m.mu.Unlock()
	}

	m.pullMu.Lock()
	if m.pullStatus.Active {
		activeModel := m.pullStatus.Model
		m.pullMu.Unlock()
		return fmt.Errorf("すでに '%s' をダウンロード中です", activeModel)
	}
	pullCtx, cancel := context.WithCancel(context.Background())
	m.pullCancel = cancel
	m.pullStatus = PullStatus{
		Active:     true,
		Model:      entry.ID,
		TotalBytes: entry.SizeBytes,
		Phase:      "downloading",
	}
	m.pullMu.Unlock()
	m.publishPull()
	m.publishStatus()

	go m.runPull(pullCtx, binPath, entry, autoStart)
	return nil
}

func (m *Manager) runPull(ctx context.Context, binPath string, entry CatalogEntry, autoStart *StartOptions) {
	targetPath := ModelFilePath(m.modelsDir, entry)
	partPath := targetPath + ".part"

	m.logs.Add("pull", fmt.Sprintf("モデル '%s' の取得を開始します (%s)", entry.ID, entry.Filename))

	cmd := exec.CommandContext(ctx, binPath, "pull", entry.ID)
	cmd.Dir = m.modelsDir
	cmd.Env = m.envWithModelDir()
	configureHiddenCommand(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.finishPull("error", err.Error(), 0, entry.SizeBytes)
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		m.finishPull("error", err.Error(), 0, entry.SizeBytes)
		return
	}

	if err := cmd.Start(); err != nil {
		m.finishPull("error", err.Error(), 0, entry.SizeBytes)
		return
	}

	guard, _ := attachProcessGuard(cmd)
	m.pullMu.Lock()
	m.pullGuard = guard
	m.pullMu.Unlock()

	go streamLogs(stdout, "pull", m.logs, nil)
	go streamLogs(stderr, "pull", m.logs, nil)

	// Poll .part file size every 500ms for smooth real-time progress reporting.
	donePoll := make(chan struct{})
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		var initialBytes int64
		if st, err := os.Stat(partPath); err == nil {
			initialBytes = st.Size()
		}
		startedAt := time.Now()

		for {
			select {
			case <-donePoll:
				return
			case <-ticker.C:
				var cur int64
				phase := "downloading"
				if st, err := os.Stat(targetPath); err == nil && st.Size() > 0 {
					cur = st.Size()
					phase = "verifying"
				} else if st, err := os.Stat(partPath); err == nil {
					cur = st.Size()
					if entry.SizeBytes > 0 && cur >= entry.SizeBytes {
						phase = "verifying"
					}
				}
				var pct float64
				if entry.SizeBytes > 0 {
					pct = float64(cur) * 100.0 / float64(entry.SizeBytes)
					if pct > 100 {
						pct = 100
					}
				}
				elapsed := time.Since(startedAt).Seconds()
				var speed float64
				if elapsed > 0.2 && cur > initialBytes {
					speed = float64(cur-initialBytes) / elapsed
				}

				m.pullMu.Lock()
				if m.pullStatus.Active {
					m.pullStatus.DownloadedBytes = cur
					m.pullStatus.TotalBytes = entry.SizeBytes
					m.pullStatus.Percent = pct
					m.pullStatus.SpeedBytesPerSec = speed
					m.pullStatus.Phase = phase
				}
				m.pullMu.Unlock()
				m.publishPull()
			}
		}
	}()

	waitErr := cmd.Wait()
	close(donePoll)

	m.pullMu.Lock()
	if m.pullGuard != nil {
		m.pullGuard.Close()
		m.pullGuard = nil
	}
	m.pullCancel = nil
	m.pullMu.Unlock()

	if errors.Is(ctx.Err(), context.Canceled) {
		m.logs.Add("pull", fmt.Sprintf("モデル '%s' の取得をキャンセルしました（次回レジューム可能）", entry.ID))
		m.finishPull("canceled", "", 0, entry.SizeBytes)
		return
	}
	if waitErr != nil {
		m.logs.Add("pull", fmt.Sprintf("モデル '%s' の取得に失敗しました: %v", entry.ID, waitErr))
		m.finishPull("error", fmt.Sprintf("モデル取得失敗: %v", waitErr), 0, entry.SizeBytes)
		return
	}

	m.logs.Add("pull", fmt.Sprintf("モデル '%s' の取得と SHA-256 検証が完了しました", entry.ID))
	m.finishPull("done", "", entry.SizeBytes, entry.SizeBytes)

	if autoStart != nil {
		if err := m.Start(context.Background(), *autoStart); err != nil {
			m.logs.Add("system", "ダウンロード後の自動起動に失敗: "+err.Error())
		}
	}
}

func (m *Manager) finishPull(phase, errMsg string, downloaded, total int64) {
	m.pullMu.Lock()
	m.pullStatus.Active = false
	m.pullStatus.Phase = phase
	m.pullStatus.Error = errMsg
	if phase == "done" {
		m.pullStatus.DownloadedBytes = total
		m.pullStatus.TotalBytes = total
		m.pullStatus.Percent = 100
		m.pullStatus.SpeedBytesPerSec = 0
	} else {
		m.pullStatus.SpeedBytesPerSec = 0
	}
	m.pullMu.Unlock()
	m.publishPull()
	m.publishStatus()
}

// CancelPull aborts an in-flight model pull (terminating child curl.exe too).
func (m *Manager) CancelPull() bool {
	m.pullMu.Lock()
	cancel := m.pullCancel
	guard := m.pullGuard
	active := m.pullStatus.Active
	m.pullMu.Unlock()

	if !active {
		return false
	}
	if cancel != nil {
		cancel()
	}
	if guard != nil {
		guard.Terminate()
	}
	return true
}

// DeleteModel deletes a downloaded model. Refuses if the embedded server is currently using it.
func (m *Manager) DeleteModel(modelID string) error {
	m.mu.Lock()
	inUse := (m.state == StateRunning || m.state == StateStarting) &&
		(m.activeOpts.Model == modelID || (modelID == "fast-24k" && m.activeOpts.CodecDecoder == "fast-24k"))
	m.mu.Unlock()
	if inUse {
		return fmt.Errorf("現在稼働中の内蔵エンジンが '%s' を使用しているため削除できません。先に停止してください", modelID)
	}
	m.pullMu.Lock()
	pulling := m.pullStatus.Active && m.pullStatus.Model == modelID
	m.pullMu.Unlock()
	if pulling {
		return fmt.Errorf("'%s' は現在ダウンロード中です", modelID)
	}

	if err := DeleteModel(m.modelsDir, modelID); err != nil {
		return err
	}
	m.logs.Add("system", fmt.Sprintf("モデル '%s' を削除しました", modelID))
	m.publishStatus()
	return nil
}

// ValidateVoiceName checks that a voice identifier is safe and non-reserved.
func ValidateVoiceName(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return "", fmt.Errorf("ボイス名を入力してください")
	}
	if strings.EqualFold(n, "none") {
		return "", fmt.Errorf("'none' は予約名のため使用できません")
	}
	if !voiceNameRegex.MatchString(n) {
		return "", fmt.Errorf("ボイス名は半角英数字・ハイフン・アンダースコア（1〜48文字、先頭は英数字）で指定してください")
	}
	return n, nil
}

// ListVoices enumerates all *.gguf voice files under data/voices.
func (m *Manager) ListVoices() ([]VoiceInfo, error) {
	entries, err := os.ReadDir(m.voicesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	voices := make([]VoiceInfo, 0)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		fname := e.Name()
		lower := strings.ToLower(fname)
		if !strings.HasSuffix(lower, ".gguf") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		shortName := fname
		if strings.HasSuffix(lower, ".voice.gguf") {
			shortName = fname[:len(fname)-len(".voice.gguf")]
		} else {
			shortName = fname[:len(fname)-len(".gguf")]
		}
		voices = append(voices, VoiceInfo{
			Name:      shortName,
			FileName:  fname,
			SizeBytes: info.Size(),
			UpdatedAt: info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(voices, func(i, j int) bool {
		return voices[i].Name < voices[j].Name
	})
	return voices, nil
}

func (m *Manager) pickDownloadedModel(preferred string, requireCaption bool) (string, error) {
	if preferred != "" {
		if entry, ok := FindCatalogEntry(preferred); ok && entry.Kind == "model" && IsModelDownloaded(m.modelsDir, entry.ID) {
			if !requireCaption || entry.VoiceCaption {
				return entry.ID, nil
			}
		}
	}
	for _, entry := range Catalog {
		if entry.Kind != "model" {
			continue
		}
		if requireCaption && !entry.VoiceCaption {
			continue
		}
		if IsModelDownloaded(m.modelsDir, entry.ID) {
			return entry.ID, nil
		}
	}
	if requireCaption {
		return "", fmt.Errorf("voice_caption に対応したモデル（v5-pdd4 / v5-pdd2 / v5）がダウンロードされていません")
	}
	return "", fmt.Errorf("モデルが1つもダウンロードされていません。先にモデルを取得してください")
}

// ImportVoiceGGUF saves an existing .voice.gguf (or .gguf) file into data/voices and reloads the server if running.
func (m *Manager) ImportVoiceGGUF(rawName string, ggufData []byte) (*VoiceInfo, error) {
	name, err := ValidateVoiceName(rawName)
	if err != nil {
		return nil, err
	}
	if len(ggufData) < 16 || string(ggufData[:4]) != "GGUF" {
		return nil, fmt.Errorf("有効な GGUF ファイルではありません（先頭ヘッダに GGUF が見つかりません）")
	}
	if len(ggufData) > maxVoiceGGUFBytes {
		return nil, fmt.Errorf("GGUF ファイルが大きすぎます（上限 64 MB。モデル本体ではなく .voice.gguf を指定してください）")
	}

	if !m.tryLockVoice() {
		return nil, fmt.Errorf("別のボイスを処理中です。完了までお待ちください")
	}
	defer m.unlockVoice()

	outPath := filepath.Join(m.voicesDir, name+".voice.gguf")
	tmpPath := outPath + ".tmp"
	if err := os.WriteFile(tmpPath, ggufData, 0o644); err != nil {
		return nil, fmt.Errorf("ボイスファイル書き込みに失敗: %w", err)
	}
	// Remove any previous .gguf / .voice.gguf variant with the same short name before renaming.
	_ = os.Remove(filepath.Join(m.voicesDir, name+".gguf"))
	_ = os.Remove(outPath)
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("ボイスファイル配置に失敗: %w", err)
	}

	m.logs.Add("voice", fmt.Sprintf("GGUF ボイス '%s' を登録しました (%d bytes)", name, len(ggufData)))
	m.reloadIfRunning()
	return m.findVoice(name)
}

// CreateVoiceFromWAV converts an uploaded WAV byte slice into a .voice.gguf file in data/voices.
func (m *Manager) CreateVoiceFromWAV(ctx context.Context, rawName string, wavData []byte, preferredModel string) (*VoiceInfo, error) {
	name, err := ValidateVoiceName(rawName)
	if err != nil {
		return nil, err
	}
	if len(wavData) < 44 || string(wavData[:4]) != "RIFF" || string(wavData[8:12]) != "WAVE" {
		return nil, fmt.Errorf("有効な WAV ファイルではありません（RIFF/WAVE ヘッダが見つかりません）")
	}
	if len(wavData) > maxVoiceWAVBytes {
		return nil, fmt.Errorf("WAV ファイルが大きすぎます（上限 32 MB）")
	}

	modelID, err := m.pickDownloadedModel(preferredModel, false)
	if err != nil {
		return nil, err
	}
	binPath, _, err := ExtractBinary(m.binDir)
	if err != nil {
		return nil, err
	}

	if !m.tryLockVoice() {
		return nil, fmt.Errorf("別のボイスを作成中です。完了までお待ちください")
	}
	defer m.unlockVoice()

	tmpFile, err := os.CreateTemp(m.voicesDir, "upload-*.wav")
	if err != nil {
		return nil, fmt.Errorf("一時ファイル作成エラー: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)
	if _, err := tmpFile.Write(wavData); err != nil {
		_ = tmpFile.Close()
		return nil, err
	}
	if err := tmpFile.Close(); err != nil {
		return nil, err
	}

	outPath := filepath.Join(m.voicesDir, name+".voice.gguf")
	m.logs.Add("voice", fmt.Sprintf("参照 WAV から固定ボイス '%s' を作成します (model=%s)", name, modelID))

	if err := m.runHelperCmd(ctx, binPath, "voice", tmpPath, outPath, "--model", modelID); err != nil {
		return nil, fmt.Errorf("ボイス作成に失敗しました: %w", err)
	}

	m.logs.Add("voice", fmt.Sprintf("固定ボイス '%s' を作成しました", name))
	m.reloadIfRunning()
	return m.findVoice(name)
}

// CreateSampleVoice synthesizes a short sample WAV using `say` and converts it into a reusable .voice.gguf.
func (m *Manager) CreateSampleVoice(ctx context.Context, rawName, preferredModel, voiceCaption, sampleText string) (*VoiceInfo, error) {
	name, err := ValidateVoiceName(rawName)
	if err != nil {
		return nil, err
	}
	caption := strings.TrimSpace(voiceCaption)
	if strings.ContainsRune(caption, '\x00') || utf8.RuneCountInString(caption) > 500 {
		return nil, fmt.Errorf("声の特徴は 500 文字以内の有効なテキストで指定してください")
	}
	modelID, err := m.pickDownloadedModel(preferredModel, caption != "")
	if err != nil {
		return nil, err
	}
	binPath, _, err := ExtractBinary(m.binDir)
	if err != nil {
		return nil, err
	}

	if !m.tryLockVoice() {
		return nil, fmt.Errorf("別のボイスを作成中です。完了までお待ちください")
	}
	defer m.unlockVoice()

	text := strings.TrimSpace(sampleText)
	if strings.ContainsRune(text, '\x00') || utf8.RuneCountInString(text) > 500 {
		return nil, fmt.Errorf("サンプルテキストは 500 文字以内の有効なテキストで指定してください")
	}
	if text == "" {
		text = "こんにちは。これは読み上げ用の固定ボイスを作成するためのサンプル音声です。よろしくお願いします。"
	}

	tmpWav := filepath.Join(m.voicesDir, fmt.Sprintf("sample-%d.wav", time.Now().UnixNano()))
	defer os.Remove(tmpWav)

	sayArgs := []string{"say", modelID, "--voice", "none", "--text", text, "-o", tmpWav}
	if caption != "" {
		sayArgs = append(sayArgs, "--voice-caption", caption)
	}

	m.logs.Add("voice", fmt.Sprintf("サンプル音声を生成して固定ボイス '%s' を作成します (model=%s)", name, modelID))
	if err := m.runHelperCmd(ctx, binPath, sayArgs...); err != nil {
		return nil, fmt.Errorf("サンプル音声の生成に失敗しました: %w", err)
	}

	outPath := filepath.Join(m.voicesDir, name+".voice.gguf")
	if err := m.runHelperCmd(ctx, binPath, "voice", tmpWav, outPath, "--model", modelID); err != nil {
		return nil, fmt.Errorf("ボイスファイルへの変換に失敗しました: %w", err)
	}

	m.logs.Add("voice", fmt.Sprintf("固定ボイス '%s' を自動作成しました", name))
	m.reloadIfRunning()
	return m.findVoice(name)
}

// DeleteVoice deletes a voice file by its short name and reloads the embedded server if running.
func (m *Manager) DeleteVoice(rawName string) error {
	name, err := ValidateVoiceName(rawName)
	if err != nil {
		return err
	}
	removed := false
	for _, candidate := range []string{name + ".voice.gguf", name + ".gguf"} {
		p := filepath.Join(m.voicesDir, candidate)
		if err := os.Remove(p); err == nil {
			removed = true
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("ボイス削除に失敗: %w", err)
		}
	}
	if !removed {
		return os.ErrNotExist
	}
	m.logs.Add("voice", fmt.Sprintf("固定ボイス '%s' を削除しました", name))
	m.reloadIfRunning()
	return nil
}

func (m *Manager) findVoice(name string) (*VoiceInfo, error) {
	voices, err := m.ListVoices()
	if err != nil {
		return nil, err
	}
	for i := range voices {
		if voices[i].Name == name {
			return &voices[i], nil
		}
	}
	return nil, os.ErrNotExist
}

func (m *Manager) tryLockVoice() bool {
	m.voiceMu.Lock()
	defer m.voiceMu.Unlock()
	if m.voiceBusy {
		return false
	}
	m.voiceBusy = true
	go m.publishStatus()
	return true
}

func (m *Manager) unlockVoice() {
	m.voiceMu.Lock()
	m.voiceBusy = false
	m.voiceMu.Unlock()
	m.publishStatus()
}

func (m *Manager) runHelperCmd(ctx context.Context, binPath string, args ...string) error {
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, binPath, args...)
	cmd.Dir = m.modelsDir
	cmd.Env = m.envWithModelDir()
	configureHiddenCommand(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	guard, _ := attachProcessGuard(cmd)
	defer func() {
		if guard != nil {
			guard.Close()
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); streamLogs(stdout, "voice", m.logs, nil) }()
	go func() { defer wg.Done(); streamLogs(stderr, "voice", m.logs, nil) }()

	waitErr := cmd.Wait()
	wg.Wait()
	return waitErr
}

func (m *Manager) reloadIfRunning() {
	m.mu.Lock()
	running := m.state == StateRunning
	opts := m.activeOpts
	m.mu.Unlock()
	if !running {
		m.publishStatus()
		return
	}
	go func() {
		m.logs.Add("system", "ボイス一覧の変更を反映するため内蔵エンジンを再起動します")
		if err := m.Start(context.Background(), opts); err != nil {
			m.logs.Add("system", "再起動に失敗しました: "+err.Error())
		}
	}()
}
