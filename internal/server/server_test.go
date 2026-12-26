package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tts-adapter/internal/embedded"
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

func adminRequest(t *testing.T, method, url string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(adminRequestedWithHeader, adminRequestedWithValue)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do admin request %s %s: %v", method, url, err)
	}
	return resp
}

func TestEndToEndAndSecurity(t *testing.T) {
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
	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := store.DefaultSettings()
	cfg.BackendMode = store.BackendModeExternal
	cfg.IrodoriBaseURL = mockIrodori.URL
	cfg.AutoPlay = false // Disable actual WASAPI playback in unit test
	if _, err := st.SaveSettings(cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	broker := events.NewBroker()
	ic := irodori.NewClient()
	emb, err := embedded.NewManager(dataDir, broker)
	if err != nil {
		t.Fatalf("embedded.NewManager: %v", err)
	}
	defer emb.Shutdown()

	pm, err := pipeline.NewManager(st, ic, emb, broker)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pm.Start(ctx)

	srvs := New("127.0.0.1:0", "127.0.0.1:0", st, ic, emb, pm, broker)
	pubSrv := httptest.NewServer(srvs.publicHandler())
	defer pubSrv.Close()
	admSrv := httptest.NewServer(srvs.adminHandler())
	defer admSrv.Close()

	// 3. Public health returns minimal JSON (no internal base_url leak)
	hResp, err := http.Get(pubSrv.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("public health: %v", err)
	}
	hBody, _ := io.ReadAll(hResp.Body)
	hResp.Body.Close()
	if hResp.StatusCode != http.StatusOK || strings.Contains(string(hBody), mockIrodori.URL) {
		t.Fatalf("unexpected public health response: status=%d body=%s", hResp.StatusCode, string(hBody))
	}

	// 4. Admin API CSRF & DNS Rebinding protection
	// 4a. Missing X-Requested-With on POST must be rejected (403)
	csrfResp, err := http.Post(admSrv.URL+"/admin/api/keys", "application/json", bytes.NewBufferString(`{"name":"csrf"}`))
	if err != nil {
		t.Fatalf("csrf post: %v", err)
	}
	csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for POST without X-Requested-With, got %d", csrfResp.StatusCode)
	}

	// 4b. Cross-site Sec-Fetch-Site must be rejected (403)
	sfsReq, _ := http.NewRequest(http.MethodPost, admSrv.URL+"/admin/api/keys", bytes.NewBufferString(`{"name":"csrf"}`))
	sfsReq.Header.Set(adminRequestedWithHeader, adminRequestedWithValue)
	sfsReq.Header.Set("Sec-Fetch-Site", "cross-site")
	sfsResp, err := http.DefaultClient.Do(sfsReq)
	if err != nil {
		t.Fatalf("sfs post: %v", err)
	}
	sfsResp.Body.Close()
	if sfsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Sec-Fetch-Site, got %d", sfsResp.StatusCode)
	}

	// 4c. Cross-site GET to /admin/api/* must be rejected (403)
	sfsGetReq, _ := http.NewRequest(http.MethodGet, admSrv.URL+"/admin/api/keys", nil)
	sfsGetReq.Header.Set("Sec-Fetch-Site", "cross-site")
	sfsGetResp, err := http.DefaultClient.Do(sfsGetReq)
	if err != nil {
		t.Fatalf("sfs get: %v", err)
	}
	sfsGetResp.Body.Close()
	if sfsGetResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site GET to /admin/api/*, got %d", sfsGetResp.StatusCode)
	}

	// 4d. DNS Rebinding (evil Host header) and strict port validation
	rebindReq, _ := http.NewRequest(http.MethodGet, admSrv.URL+"/admin/api/keys", nil)
	rebindReq.Host = "evil.example:8091"
	rebindResp, err := http.DefaultClient.Do(rebindReq)
	if err != nil {
		t.Fatalf("rebind get: %v", err)
	}
	rebindResp.Body.Close()
	if rebindResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for DNS rebinding Host, got %d", rebindResp.StatusCode)
	}

	strictSrv := &Servers{adminAddr: "127.0.0.1:8091"}
	if strictSrv.isAllowedAdminHost("127.0.0.1") {
		t.Fatalf("expected missing port to be rejected when bound to non-80 port")
	}
	if !strictSrv.isAllowedAdminHost("127.0.0.1:8091") || !strictSrv.isAllowedAdminHost("localhost:8091") {
		t.Fatalf("expected matching local host:port to be allowed")
	}

	// 4e. Invalid scheme for irodori_base_url must be rejected (400)
	badURLResp := adminRequest(t, http.MethodGet, admSrv.URL+"/admin/api/irodori/health?base_url=file:///etc/passwd", nil)
	badURLResp.Body.Close()
	if badURLResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-http base_url, got %d", badURLResp.StatusCode)
	}

	// 5. Unauthenticated public speak must be rejected (401)
	resp, err := http.Post(pubSrv.URL+"/api/v1/speak", "application/json", bytes.NewBufferString(`{"text":"hello"}`))
	if err != nil {
		t.Fatalf("unauth request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without API key, got %d", resp.StatusCode)
	}

	// 6. Issue two API keys via Admin API
	resp = adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/keys", bytes.NewBufferString(`{"name":"client-a"}`))
	var keyA store.CreatedAPIKey
	if err := json.NewDecoder(resp.Body).Decode(&keyA); err != nil {
		t.Fatalf("decode keyA: %v", err)
	}
	resp.Body.Close()
	if keyA.PlainKey == "" {
		t.Fatalf("expected non-empty plain_key")
	}

	resp = adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/keys", bytes.NewBufferString(`{"name":"client-b"}`))
	var keyB store.CreatedAPIKey
	_ = json.NewDecoder(resp.Body).Decode(&keyB)
	resp.Body.Close()

	// 7. Check irodori health via Admin API
	resp = adminRequest(t, http.MethodGet, admSrv.URL+"/admin/api/irodori/health", nil)
	var health irodori.HealthResult
	_ = json.NewDecoder(resp.Body).Decode(&health)
	resp.Body.Close()
	if !health.Reachable || len(health.Models) != 1 || health.Models[0] != "irodori-tts-v5-mf" {
		t.Fatalf("unexpected health result: %+v", health)
	}

	// 8. Overlong text must be rejected (400)
	longText := strings.Repeat("あ", pipeline.MaxTextRunes+1)
	longBody, _ := json.Marshal(map[string]string{"text": longText})
	longReq, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewReader(longBody))
	longReq.Header.Set("Authorization", "Bearer "+keyA.PlainKey)
	longResp, err := http.DefaultClient.Do(longReq)
	if err != nil {
		t.Fatalf("long speak: %v", err)
	}
	longResp.Body.Close()
	if longResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for overlong text, got %d", longResp.StatusCode)
	}

	// 9. Send valid text with Bearer API key A
	req, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewBufferString(`{"text":"テスト音声です"}`))
	req.Header.Set("Authorization", "Bearer "+keyA.PlainKey)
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

	// 10. Poll job with key A until synthesized ("ready") and verify no audio_path leaked
	deadline := time.Now().Add(5 * time.Second)
	var job publicJobView
	var rawJobBody []byte
	for time.Now().Before(deadline) {
		jReq, _ := http.NewRequest(http.MethodGet, pubSrv.URL+"/api/v1/jobs/"+speakResp.JobID, nil)
		jReq.Header.Set("X-API-Key", keyA.PlainKey)
		jResp, err := http.DefaultClient.Do(jReq)
		if err != nil {
			t.Fatalf("get job: %v", err)
		}
		rawJobBody, _ = io.ReadAll(jResp.Body)
		jResp.Body.Close()
		_ = json.Unmarshal(rawJobBody, &job)
		if job.Status == store.StatusReady {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if job.Status != store.StatusReady {
		t.Fatalf("expected job status ready, got %s", job.Status)
	}
	if job.DurationMs <= 0 {
		t.Fatalf("expected positive duration_ms, got %d", job.DurationMs)
	}
	if strings.Contains(string(rawJobBody), "audio_path") {
		t.Fatalf("public job response must not leak audio_path: %s", string(rawJobBody))
	}

	// 11. IDOR check: key B must NOT be able to read key A's job (404)
	idorReq, _ := http.NewRequest(http.MethodGet, pubSrv.URL+"/api/v1/jobs/"+speakResp.JobID, nil)
	idorReq.Header.Set("X-API-Key", keyB.PlainKey)
	idorResp, err := http.DefaultClient.Do(idorReq)
	if err != nil {
		t.Fatalf("idor request: %v", err)
	}
	idorResp.Body.Close()
	if idorResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-key job access, got %d", idorResp.StatusCode)
	}

	// 12. Retrying a non-failed (ready) job must be rejected (400)
	retryResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/history/"+speakResp.JobID+"/retry", nil)
	retryResp.Body.Close()
	if retryResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when retrying ready job, got %d", retryResp.StatusCode)
	}

	// 13. Fetch generated WAV via Admin API
	audioResp := adminRequest(t, http.MethodGet, admSrv.URL+"/admin/api/history/"+speakResp.JobID+"/audio", nil)
	gotAudio, _ := io.ReadAll(audioResp.Body)
	audioResp.Body.Close()
	if audioResp.StatusCode != http.StatusOK || !bytes.Equal(gotAudio, wavData) {
		t.Fatalf("audio mismatch: status=%d len=%d", audioResp.StatusCode, len(gotAudio))
	}

	// 14. Revoke key A and verify subsequent requests fail with 401
	revResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/keys/"+keyA.ID+"/revoke", nil)
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on revoke, got %d", revResp.StatusCode)
	}

	req2, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewBufferString(`{"text":"should fail"}`))
	req2.Header.Set("Authorization", "Bearer "+keyA.PlainKey)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("revoked request: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked key, got %d", resp2.StatusCode)
	}

	// 15. Embedded Admin API status & validation checks
	embResp := adminRequest(t, http.MethodGet, admSrv.URL+"/admin/api/embedded/status", nil)
	var embStatus embedded.Status
	if err := json.NewDecoder(embResp.Body).Decode(&embStatus); err != nil {
		t.Fatalf("decode embedded status: %v", err)
	}
	embResp.Body.Close()
	if embStatus.State != embedded.StateStopped || len(embStatus.Models) < 4 {
		t.Fatalf("unexpected embedded status: %+v", embStatus)
	}

	// Starting embedded server with an undownloaded or invalid/flag-like model must return 400
	for _, badModel := range []string{"irodori-tts-v5-mf", "--api-key-file=foo.gguf", "C:\\Windows\\evil.gguf", "fast-24k"} {
		body, _ := json.Marshal(map[string]string{"model": badModel})
		startResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/embedded/start", bytes.NewReader(body))
		startResp.Body.Close()
		if startResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 when starting with model %q, got %d", badModel, startResp.StatusCode)
		}
	}

	// Invalid voice name must be rejected
	badVoiceResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/embedded/voices/generate", bytes.NewBufferString(`{"name":"../evil"}`))
	badVoiceResp.Body.Close()
	if badVoiceResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid voice name, got %d", badVoiceResp.StatusCode)
	}

	// 16. Import .voice.gguf via multipart upload and set as default voice
	var mpBuf bytes.Buffer
	mpWriter := multipart.NewWriter(&mpBuf)
	_ = mpWriter.WriteField("name", "imported_v1")
	_ = mpWriter.WriteField("set_default", "1")
	part, err := mpWriter.CreateFormFile("file", "imported_v1.voice.gguf")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = part.Write(append([]byte("GGUF"), make([]byte, 32)...))
	_ = mpWriter.Close()

	impReq, _ := http.NewRequest(http.MethodPost, admSrv.URL+"/admin/api/embedded/voices/import", &mpBuf)
	impReq.Header.Set("Content-Type", mpWriter.FormDataContentType())
	impReq.Header.Set(adminRequestedWithHeader, adminRequestedWithValue)
	impResp, err := http.DefaultClient.Do(impReq)
	if err != nil {
		t.Fatalf("import voice request: %v", err)
	}
	impResp.Body.Close()
	if impResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for GGUF import, got %d", impResp.StatusCode)
	}

	updatedCfg, err := st.GetSettings()
	if err != nil || updatedCfg.DefaultVoice != "imported_v1" {
		t.Fatalf("expected default_voice=imported_v1 after import, got %+v (err=%v)", updatedCfg, err)
	}
}
