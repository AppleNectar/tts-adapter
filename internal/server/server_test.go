package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tts-adapter/internal/e2ee"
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

func mustEncryptSpeak(t *testing.T, kid, pubKey string, payload e2ee.SpeakPayload) []byte {
	t.Helper()
	env, err := e2ee.Encrypt(kid, pubKey, payload)
	if err != nil {
		t.Fatalf("e2ee.Encrypt: %v", err)
	}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return b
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
	csrfResp, err := http.Post(admSrv.URL+"/admin/api/keys", "application/json", bytes.NewBufferString(`{"name":"csrf"}`))
	if err != nil {
		t.Fatalf("csrf post: %v", err)
	}
	csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for POST without X-Requested-With, got %d", csrfResp.StatusCode)
	}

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

	// 6. Issue two API keys via Admin API & fetch initial active E2EE key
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

	e2eeResp := adminRequest(t, http.MethodGet, admSrv.URL+"/admin/api/e2ee/keys", nil)
	e2eeRaw, _ := io.ReadAll(e2eeResp.Body)
	e2eeResp.Body.Close()
	if e2eeResp.StatusCode != http.StatusOK || strings.Contains(string(e2eeRaw), "private_key") {
		t.Fatalf("unexpected e2ee keys response: status=%d body=%s", e2eeResp.StatusCode, string(e2eeRaw))
	}
	var e2eeList struct {
		ProtocolVersion int             `json:"protocol_version"`
		Alg             string          `json:"alg"`
		Items           []store.E2EEKey `json:"items"`
	}
	if err := json.Unmarshal(e2eeRaw, &e2eeList); err != nil || len(e2eeList.Items) != 1 || e2eeList.Items[0].Status != store.E2EEKeyStatusActive {
		t.Fatalf("expected 1 active e2ee key, got %+v (err=%v)", e2eeList, err)
	}
	key1 := e2eeList.Items[0]

	// 7. Plaintext request with valid API key MUST be rejected (400)
	plainReq, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewBufferString(`{"text":"plaintext must fail"}`))
	plainReq.Header.Set("X-API-Key", keyA.PlainKey)
	plainReq.Header.Set("Content-Type", "application/json")
	plainResp, err := http.DefaultClient.Do(plainReq)
	if err != nil {
		t.Fatalf("plaintext speak: %v", err)
	}
	plainResp.Body.Close()
	if plainResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for plaintext speak request, got %d", plainResp.StatusCode)
	}

	// 8. Check irodori health via Admin API
	resp = adminRequest(t, http.MethodGet, admSrv.URL+"/admin/api/irodori/health", nil)
	var health irodori.HealthResult
	_ = json.NewDecoder(resp.Body).Decode(&health)
	resp.Body.Close()
	if !health.Reachable || len(health.Models) != 1 || health.Models[0] != "irodori-tts-v5-mf" {
		t.Fatalf("unexpected health result: %+v", health)
	}

	// 9. Overlong text inside E2EE envelope must be rejected (400)
	longBody := mustEncryptSpeak(t, key1.KeyID, key1.PublicKey, e2ee.SpeakPayload{
		MsgID: "msg-overlong-000000000001",
		TS:    time.Now().Unix(),
		Text:  strings.Repeat("あ", pipeline.MaxTextRunes+1),
	})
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

	// 10. Expired timestamp inside E2EE envelope must be rejected (400)
	staleBody := mustEncryptSpeak(t, key1.KeyID, key1.PublicKey, e2ee.SpeakPayload{
		MsgID: "msg-stale-000000000000001",
		TS:    time.Now().Add(-10 * time.Minute).Unix(),
		Text:  "stale message",
	})
	staleReq, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewReader(staleBody))
	staleReq.Header.Set("X-API-Key", keyA.PlainKey)
	staleResp, err := http.DefaultClient.Do(staleReq)
	if err != nil {
		t.Fatalf("stale speak: %v", err)
	}
	staleResp.Body.Close()
	if staleResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for expired timestamp, got %d", staleResp.StatusCode)
	}

	// 11. Send valid E2EE encrypted message with Bearer API key A
	secretText := "テスト音声です_秘密の本文"
	validEnvBytes := mustEncryptSpeak(t, key1.KeyID, key1.PublicKey, e2ee.SpeakPayload{
		MsgID: "msg-valid-000000000000001",
		TS:    time.Now().Unix(),
		Text:  secretText,
	})
	req, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewReader(validEnvBytes))
	req.Header.Set("Authorization", "Bearer "+keyA.PlainKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("speak request: %v", err)
	}
	speakRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d: %s", resp.StatusCode, string(speakRaw))
	}
	// Response MUST NOT echo decrypted plaintext
	if strings.Contains(string(speakRaw), secretText) || strings.Contains(string(speakRaw), `"text"`) {
		t.Fatalf("speak response must not leak decrypted text: %s", string(speakRaw))
	}
	var speakResp struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(speakRaw, &speakResp)

	// 11b. Replaying the exact same envelope MUST be rejected (409 Conflict)
	replayReq, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewReader(validEnvBytes))
	replayReq.Header.Set("X-API-Key", keyA.PlainKey)
	replayReq.Header.Set("Content-Type", "application/json")
	replayResp, err := http.DefaultClient.Do(replayReq)
	if err != nil {
		t.Fatalf("replay speak: %v", err)
	}
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for replayed envelope, got %d", replayResp.StatusCode)
	}

	// 12. Poll job with key A until synthesized ("ready") and verify no plaintext/audio_path leaked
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
	for _, forbidden := range []string{"audio_path", secretText, `"text"`, `"model"`, `"voice"`} {
		if strings.Contains(string(rawJobBody), forbidden) {
			t.Fatalf("public job response must not leak %s: %s", forbidden, string(rawJobBody))
		}
	}

	// 13. Key rotation grace period (decrypt_only) & revocation
	rotResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/e2ee/keys/rotate", bytes.NewBufferString(`{"label":"rotated-v2"}`))
	var key2 store.E2EEKey
	if err := json.NewDecoder(rotResp.Body).Decode(&key2); err != nil {
		t.Fatalf("decode rotated key: %v", err)
	}
	rotResp.Body.Close()
	if rotResp.StatusCode != http.StatusCreated || key2.KeyID == key1.KeyID {
		t.Fatalf("unexpected rotate response: status=%d key=%+v", rotResp.StatusCode, key2)
	}

	// Old key (now decrypt_only) still works during migration window
	oldKeyBody := mustEncryptSpeak(t, key1.KeyID, key1.PublicKey, e2ee.SpeakPayload{
		MsgID: "msg-old-key-grace-0000001",
		TS:    time.Now().Unix(),
		Text:  "旧鍵移行猶予テスト",
	})
	oldKeyReq, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewReader(oldKeyBody))
	oldKeyReq.Header.Set("X-API-Key", keyA.PlainKey)
	oldKeyResp, err := http.DefaultClient.Do(oldKeyReq)
	if err != nil {
		t.Fatalf("old key speak: %v", err)
	}
	oldKeyResp.Body.Close()
	if oldKeyResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 for decrypt_only old key, got %d", oldKeyResp.StatusCode)
	}

	// New key works
	newKeyBody := mustEncryptSpeak(t, key2.KeyID, key2.PublicKey, e2ee.SpeakPayload{
		MsgID: "msg-new-key-0000000000001",
		TS:    time.Now().Unix(),
		Text:  "新鍵テスト",
	})
	newKeyReq, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewReader(newKeyBody))
	newKeyReq.Header.Set("X-API-Key", keyA.PlainKey)
	newKeyResp, err := http.DefaultClient.Do(newKeyReq)
	if err != nil {
		t.Fatalf("new key speak: %v", err)
	}
	newKeyResp.Body.Close()
	if newKeyResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 for new active key, got %d", newKeyResp.StatusCode)
	}

	// Revoke old key -> must reject immediately, then allow deletion
	revE2EEResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/e2ee/keys/"+key1.KeyID+"/revoke", nil)
	revE2EEResp.Body.Close()
	if revE2EEResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on e2ee revoke, got %d", revE2EEResp.StatusCode)
	}

	revokedKeyBody := mustEncryptSpeak(t, key1.KeyID, key1.PublicKey, e2ee.SpeakPayload{
		MsgID: "msg-revoked-key-000000001",
		TS:    time.Now().Unix(),
		Text:  "失効鍵テスト",
	})
	revokedKeyReq, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewReader(revokedKeyBody))
	revokedKeyReq.Header.Set("X-API-Key", keyA.PlainKey)
	revokedKeyResp, err := http.DefaultClient.Do(revokedKeyReq)
	if err != nil {
		t.Fatalf("revoked e2ee key speak: %v", err)
	}
	revokedKeyResp.Body.Close()
	if revokedKeyResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for revoked e2ee key, got %d", revokedKeyResp.StatusCode)
	}

	delE2EEResp := adminRequest(t, http.MethodDelete, admSrv.URL+"/admin/api/e2ee/keys/"+key1.KeyID, nil)
	delE2EEResp.Body.Close()
	if delE2EEResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on deleting revoked e2ee key, got %d", delE2EEResp.StatusCode)
	}

	// 14. IDOR check: key B must NOT be able to read key A's job (404)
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

	// 15. Retrying a non-failed (ready) job must be rejected (400)
	retryResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/history/"+speakResp.JobID+"/retry", nil)
	retryResp.Body.Close()
	if retryResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when retrying ready job, got %d", retryResp.StatusCode)
	}

	// 16. Fetch generated WAV via Admin API
	audioResp := adminRequest(t, http.MethodGet, admSrv.URL+"/admin/api/history/"+speakResp.JobID+"/audio", nil)
	gotAudio, _ := io.ReadAll(audioResp.Body)
	audioResp.Body.Close()
	if audioResp.StatusCode != http.StatusOK || !bytes.Equal(gotAudio, wavData) {
		t.Fatalf("audio mismatch: status=%d len=%d", audioResp.StatusCode, len(gotAudio))
	}

	// 17. Revoke API key A and verify subsequent requests fail with 401
	revResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/keys/"+keyA.ID+"/revoke", nil)
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on revoke, got %d", revResp.StatusCode)
	}

	req2, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/api/v1/speak", bytes.NewReader(newKeyBody))
	req2.Header.Set("Authorization", "Bearer "+keyA.PlainKey)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("revoked request: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked key, got %d", resp2.StatusCode)
	}

	// 18. Embedded Admin API status & validation checks
	embResp := adminRequest(t, http.MethodGet, admSrv.URL+"/admin/api/embedded/status", nil)
	var embStatus embedded.Status
	if err := json.NewDecoder(embResp.Body).Decode(&embStatus); err != nil {
		t.Fatalf("decode embedded status: %v", err)
	}
	embResp.Body.Close()
	if embStatus.State != embedded.StateStopped || len(embStatus.Models) < 4 {
		t.Fatalf("unexpected embedded status: %+v", embStatus)
	}

	for _, badModel := range []string{"irodori-tts-v5-mf", "--api-key-file=foo.gguf", "C:\\Windows\\evil.gguf", "fast-24k"} {
		body, _ := json.Marshal(map[string]string{"model": badModel})
		startResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/embedded/start", bytes.NewReader(body))
		startResp.Body.Close()
		if startResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 when starting with model %q, got %d", badModel, startResp.StatusCode)
		}
	}

	badVoiceResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/embedded/voices/generate", bytes.NewBufferString(`{"name":"../evil"}`))
	badVoiceResp.Body.Close()
	if badVoiceResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid voice name, got %d", badVoiceResp.StatusCode)
	}

	// 19. Import .voice.gguf via multipart upload and set as default voice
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

func TestPublicRateLimiter(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	broker := events.NewBroker()
	srvs := New("127.0.0.1:0", "127.0.0.1:0", st, irodori.NewClient(), nil, nil, broker)
	srvs.pubLimiter = newTokenBucket(0.1, 2)

	pubSrv := httptest.NewServer(srvs.publicHandler())
	defer pubSrv.Close()

	for i := 0; i < 2; i++ {
		resp, err := http.Post(pubSrv.URL+"/api/v1/speak", "application/json", bytes.NewBufferString(`{}`))
		if err != nil {
			t.Fatalf("req %d: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 before rate limit, got %d", resp.StatusCode)
		}
	}

	resp, err := http.Post(pubSrv.URL+"/api/v1/speak", "application/json", bytes.NewBufferString(`{}`))
	if err != nil {
		t.Fatalf("req 3: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after burst exhausted, got %d", resp.StatusCode)
	}
}

// TestNodeJSEncryptInterop verifies live Node.js -> Go decryption interoperability when node is available.
func TestNodeJSEncryptInterop(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed on PATH; skipping live Node.js interop test")
	}

	kp, err := e2ee.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}

	scriptPath := filepath.Join("..", "..", "scripts", "e2ee-encrypt.mjs")
	cmd := exec.Command(nodeBin, scriptPath, "--kid", kp.KeyID, "--pub", kp.PublicKey)
	cmd.Stdin = strings.NewReader(`{"text":"Node.jsからのE2E相互運用テスト","model":"irodori-tts-v5-mf","voice":"myvoice","auto_play":false}`)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node script failed: %v\noutput: %s", err, string(out))
	}

	var env e2ee.Envelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("unmarshal node output: %v (raw=%s)", err, string(out))
	}

	payload, err := e2ee.Decrypt(env, kp.PrivateKey, time.Now().UTC())
	if err != nil {
		t.Fatalf("Go failed to decrypt Node.js envelope: %v", err)
	}
	if payload.Text != "Node.jsからのE2E相互運用テスト" || payload.Voice != "myvoice" || payload.AutoPlay == nil || *payload.AutoPlay {
		t.Fatalf("decrypted payload mismatch: %+v", payload)
	}
	fmt.Printf("Node.js -> Go E2EE interop verified (kid=%s)\n", kp.KeyID)
}
