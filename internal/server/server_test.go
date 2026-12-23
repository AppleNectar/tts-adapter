package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tts-adapter/internal/events"
	"tts-adapter/internal/irodori"
	"tts-adapter/internal/pipeline"
	"tts-adapter/internal/store"
)

// makeSilentWAV builds a minimal valid 16-bit PCM mono WAV file (100ms of silence at 16kHz).
func makeSilentWAV() []byte {
	const sampleRate = 16000
	const numSamples = sampleRate / 10 // 100ms
	const dataSize = numSamples * 2    // 16-bit mono

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // mono
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataSize))
	buf.Write(make([]byte, dataSize))
	return buf.Bytes()
}

func TestEndToEndFlow(t *testing.T) {
	// 1. Mock irodori-cpu server
	wavData := makeSilentWAV()
	mockIrodori := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"irodori-tts-v5-mf"}]}`))
		case "/v1/audio/speech":
			var req irodori.SpeechRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if req.Input == "" {
				http.Error(w, "empty input", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wavData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockIrodori.Close()

	// 2. Initialize store, pipeline, and servers
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := store.DefaultSettings()
	cfg.IrodoriBaseURL = mockIrodori.URL
	cfg.AutoPlay = false // Disable actual WASAPI playback in unit test
	if _, err := st.SaveSettings(cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	broker := events.NewBroker()
	ic := irodori.NewClient()
	pm, err := pipeline.NewManager(st, ic, broker)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pm.Start(ctx)

	srvs := New("127.0.0.1:0", "127.0.0.1:0", st, ic, pm, broker)
	pubSrv := httptest.NewServer(srvs.publicHandler())
	defer pubSrv.Close()
	admSrv := httptest.NewServer(srvs.adminHandler())
	defer admSrv.Close()

	// 3. Unauthenticated request must be rejected (401)
	resp, err := http.Post(pubSrv.URL+"/api/v1/speak", "application/json", bytes.NewBufferString(`{"text":"hello"}`))
	if err != nil {
		t.Fatalf("unauth request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without API key, got %d", resp.StatusCode)
	}

	// 4. Issue API key via Admin API
	resp, err = http.Post(admSrv.URL+"/admin/api/keys", "application/json", bytes.NewBufferString(`{"name":"test-client"}`))
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	var created store.CreatedAPIKey
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode created key: %v", err)
	}
	resp.Body.Close()
	if created.PlainKey == "" {
		t.Fatalf("expected non-empty plain_key")
	}

	// 5. Check irodori health via Admin API
	resp, err = http.Get(admSrv.URL + "/admin/api/irodori/health")
	if err != nil {
		t.Fatalf("health check: %v", err)
	}
	var health irodori.HealthResult
	_ = json.NewDecoder(resp.Body).Decode(&health)
	resp.Body.Close()
	if !health.Reachable || len(health.Models) != 1 || health.Models[0] != "irodori-tts-v5-mf" {
		t.Fatalf("unexpected health result: %+v", health)
	}

	// 6. Send text with Bearer API key
	req, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewBufferString(`{"text":"テスト音声です"}`))
	req.Header.Set("Authorization", "Bearer "+created.PlainKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("speak request: %v", err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d", resp.StatusCode)
	}
	var speakResp struct {
		JobID string `json:"job_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&speakResp)
	resp.Body.Close()

	// 7. Poll job until synthesized ("ready")
	deadline := time.Now().Add(5 * time.Second)
	var job store.Job
	for time.Now().Before(deadline) {
		jReq, _ := http.NewRequest(http.MethodGet, pubSrv.URL+"/api/v1/jobs/"+speakResp.JobID, nil)
		jReq.Header.Set("X-API-Key", created.PlainKey)
		jResp, err := http.DefaultClient.Do(jReq)
		if err != nil {
			t.Fatalf("get job: %v", err)
		}
		_ = json.NewDecoder(jResp.Body).Decode(&job)
		jResp.Body.Close()
		if job.Status == store.StatusReady {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if job.Status != store.StatusReady {
		t.Fatalf("expected job status ready, got %s (err=%s)", job.Status, job.ErrorMessage)
	}
	if job.DurationMs <= 0 {
		t.Fatalf("expected positive duration_ms, got %d", job.DurationMs)
	}

	// 8. Fetch generated WAV via Admin API
	audioResp, err := http.Get(admSrv.URL + "/admin/api/history/" + speakResp.JobID + "/audio")
	if err != nil {
		t.Fatalf("get audio: %v", err)
	}
	gotAudio, _ := io.ReadAll(audioResp.Body)
	audioResp.Body.Close()
	if audioResp.StatusCode != http.StatusOK || !bytes.Equal(gotAudio, wavData) {
		t.Fatalf("audio mismatch: status=%d len=%d", audioResp.StatusCode, len(gotAudio))
	}

	// 9. Revoke key and verify subsequent requests fail with 401
	revResp, err := http.Post(admSrv.URL+"/admin/api/keys/"+created.ID+"/revoke", "application/json", nil)
	if err != nil {
		t.Fatalf("revoke key: %v", err)
	}
	revResp.Body.Close()

	req2, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewBufferString(`{"text":"should fail"}`))
	req2.Header.Set("Authorization", "Bearer "+created.PlainKey)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("revoked request: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked key, got %d", resp2.StatusCode)
	}
}
