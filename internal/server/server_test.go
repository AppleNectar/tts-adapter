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

	// 3. Public health requires API key authentication (unauthenticated callers must get 401)
	hResp, err := http.Get(pubSrv.URL + "/api/v1/health")
	if err != nil {
		t.Fatalf("public health unauth: %v", err)
	}
	hResp.Body.Close()
	if hResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated public health, got %d", hResp.StatusCode)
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

	// Authenticated /api/v1/health returns 200 minimal JSON (no internal base_url leak)
	authHealthReq, _ := http.NewRequest(http.MethodGet, pubSrv.URL+"/api/v1/health", nil)
	authHealthReq.Header.Set("X-API-Key", keyA.PlainKey)
	authHealthResp, err := http.DefaultClient.Do(authHealthReq)
	if err != nil {
		t.Fatalf("authenticated public health: %v", err)
	}
	authHealthBody, _ := io.ReadAll(authHealthResp.Body)
	authHealthResp.Body.Close()
	if authHealthResp.StatusCode != http.StatusOK || strings.Contains(string(authHealthBody), mockIrodori.URL) {
		t.Fatalf("unexpected authenticated public health response: status=%d body=%s", authHealthResp.StatusCode, string(authHealthBody))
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

func TestRelayAdminAPIAndSecurity(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	broker := events.NewBroker()
	srvs := New("127.0.0.1:0", "127.0.0.1:0", st, irodori.NewClient(), nil, nil, broker)
	admSrv := httptest.NewServer(srvs.adminHandler())
	defer admSrv.Close()
	defer srvs.Shutdown(context.Background())

	// 1. Default GET /admin/api/relay
	resp, err := http.Get(admSrv.URL + "/admin/api/relay")
	if err != nil {
		t.Fatalf("get relay: %v", err)
	}
	var stInit struct {
		Enabled  bool   `json:"enabled"`
		State    string `json:"state"`
		HasToken bool   `json:"has_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&stInit)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || stInit.Enabled || stInit.HasToken || stInit.State != "disabled" {
		t.Fatalf("unexpected initial relay status: code=%d %+v", resp.StatusCode, stInit)
	}

	// 2. CSRF protection on generate-token (missing X-Requested-With -> 403)
	csrfResp, err := http.Post(admSrv.URL+"/admin/api/relay/generate-token", "application/json", nil)
	if err != nil {
		t.Fatalf("csrf req: %v", err)
	}
	csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF header, got %d", csrfResp.StatusCode)
	}

	// 3. Valid token generation
	genResp := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/relay/generate-token", nil)
	var genBody struct {
		RelayToken string `json:"relay_token"`
	}
	_ = json.NewDecoder(genResp.Body).Decode(&genBody)
	genResp.Body.Close()
	if genResp.StatusCode != http.StatusOK || !strings.HasPrefix(genBody.RelayToken, "ttsr_") || len(genBody.RelayToken) < 32 {
		t.Fatalf("unexpected generated token: code=%d %q", genResp.StatusCode, genBody.RelayToken)
	}

	// 4. Reject SSRF / unsafe URLs
	badURLs := []string{
		"http://relay.example.workers.dev",
		"https://127.0.0.1:8090",
		"https://169.254.169.254",
		"https://localhost",
		"https://user:pass@relay.example.workers.dev",
		"https://relay.example.workers.dev/admin",
	}
	for _, u := range badURLs {
		body, _ := json.Marshal(map[string]any{
			"enabled":     false,
			"relay_url":   u,
			"relay_token": genBody.RelayToken,
		})
		r := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/relay", bytes.NewReader(body))
		r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Errorf("expected 400 for unsafe relay URL %q, got %d", u, r.StatusCode)
		}
	}

	// 5. Reject weak token and enabled without token
	weakBody := `{"enabled":false,"relay_url":"https://relay.example.workers.dev","relay_token":"too-short"}`
	rWeak := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/relay", strings.NewReader(weakBody))
	rWeak.Body.Close()
	if rWeak.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for weak token, got %d", rWeak.StatusCode)
	}

	noTokBody := `{"enabled":true,"relay_url":"https://relay.example.workers.dev"}`
	rNoTok := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/relay", strings.NewReader(noTokBody))
	rNoTok.Body.Close()
	if rNoTok.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for enabled without token, got %d", rNoTok.StatusCode)
	}

	// 6. Save valid config (disabled so it doesn't dial external network during unit test) and verify token is never leaked in GET
	okPayload, _ := json.Marshal(map[string]any{
		"enabled":     false,
		"relay_url":   "https://tts-relay.example.workers.dev/",
		"relay_token": genBody.RelayToken,
	})
	rSave := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/relay", bytes.NewReader(okPayload))
	saveRaw, _ := io.ReadAll(rSave.Body)
	rSave.Body.Close()
	if rSave.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 saving relay config, got %d: %s", rSave.StatusCode, string(saveRaw))
	}
	if strings.Contains(string(saveRaw), genBody.RelayToken) {
		t.Fatalf("PUT /admin/api/relay must never echo plaintext relay token")
	}

	rGet, err := http.Get(admSrv.URL + "/admin/api/relay")
	if err != nil {
		t.Fatalf("get relay after save: %v", err)
	}
	getRaw, _ := io.ReadAll(rGet.Body)
	rGet.Body.Close()
	if strings.Contains(string(getRaw), genBody.RelayToken) {
		t.Fatalf("GET /admin/api/relay must never leak plaintext relay token")
	}
	if !strings.Contains(string(getRaw), `"has_token":true`) || !strings.Contains(string(getRaw), `"relay_url":"https://tts-relay.example.workers.dev"`) {
		t.Fatalf("unexpected GET /admin/api/relay body: %s", string(getRaw))
	}

	// 7. Disconnect preserves URL & token; clear_token removes token
	rDisc := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/relay/disconnect", nil)
	discRaw, _ := io.ReadAll(rDisc.Body)
	rDisc.Body.Close()
	if rDisc.StatusCode != http.StatusOK || !strings.Contains(string(discRaw), `"has_token":true`) {
		t.Fatalf("disconnect should preserve token: code=%d body=%s", rDisc.StatusCode, string(discRaw))
	}

	rClear := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/relay", strings.NewReader(`{"enabled":false,"relay_url":"https://tts-relay.example.workers.dev","clear_token":true}`))
	clearRaw, _ := io.ReadAll(rClear.Body)
	rClear.Body.Close()
	if rClear.StatusCode != http.StatusOK || !strings.Contains(string(clearRaw), `"has_token":false`) {
		t.Fatalf("clear_token failed: code=%d body=%s", rClear.StatusCode, string(clearRaw))
	}
}

func TestNgrokAdminAPIAndSecurity(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	broker := events.NewBroker()
	srvs := New("127.0.0.1:0", "127.0.0.1:0", st, irodori.NewClient(), nil, nil, broker)
	admSrv := httptest.NewServer(srvs.adminHandler())
	defer admSrv.Close()
	defer srvs.Shutdown(context.Background())

	// 1. Default GET /admin/api/ngrok
	resp, err := http.Get(admSrv.URL + "/admin/api/ngrok")
	if err != nil {
		t.Fatalf("get ngrok: %v", err)
	}
	var stInit struct {
		Enabled  bool   `json:"enabled"`
		State    string `json:"state"`
		HasToken bool   `json:"has_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&stInit)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || stInit.Enabled || stInit.HasToken || stInit.State != "disabled" {
		t.Fatalf("unexpected initial ngrok status: code=%d %+v", resp.StatusCode, stInit)
	}

	// 2. CSRF protection on PUT /admin/api/ngrok
	reqNoCSRF, _ := http.NewRequest(http.MethodPut, admSrv.URL+"/admin/api/ngrok", strings.NewReader(`{"enabled":false}`))
	reqNoCSRF.Header.Set("Content-Type", "application/json")
	csrfResp, err := http.DefaultClient.Do(reqNoCSRF)
	if err != nil {
		t.Fatalf("csrf req: %v", err)
	}
	csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF header, got %d", csrfResp.StatusCode)
	}

	// 3. Reject invalid domains & weak/missing token
	tok := "2test_ngrok_authtoken_0123456789abcdef"
	for _, badDomain := range []string{"http://foo.ngrok-free.app", "127.0.0.1", "localhost", "foo.ngrok-free.app/admin"} {
		body, _ := json.Marshal(map[string]any{
			"enabled":   false,
			"domain":    badDomain,
			"authtoken": tok,
		})
		r := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/ngrok", bytes.NewReader(body))
		r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Errorf("expected 400 for invalid ngrok domain %q, got %d", badDomain, r.StatusCode)
		}
	}

	rNoTok := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/ngrok", strings.NewReader(`{"enabled":true,"domain":"demo.ngrok-free.app"}`))
	rNoTok.Body.Close()
	if rNoTok.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for enabled ngrok without token, got %d", rNoTok.StatusCode)
	}

	// 4. Save valid config (disabled so no live network call), verify domain normalization and no token leakage
	okPayload, _ := json.Marshal(map[string]any{
		"enabled":   false,
		"domain":    "https://Demo-Host.ngrok-free.app/",
		"authtoken": tok,
	})
	rSave := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/ngrok", bytes.NewReader(okPayload))
	saveRaw, _ := io.ReadAll(rSave.Body)
	rSave.Body.Close()
	if rSave.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 saving ngrok config, got %d: %s", rSave.StatusCode, string(saveRaw))
	}
	if strings.Contains(string(saveRaw), tok) {
		t.Fatalf("PUT /admin/api/ngrok must never echo plaintext authtoken")
	}
	if !strings.Contains(string(saveRaw), `"domain":"demo-host.ngrok-free.app"`) || !strings.Contains(string(saveRaw), `"has_token":true`) {
		t.Fatalf("unexpected PUT /admin/api/ngrok response: %s", string(saveRaw))
	}

	// 5. GET never leaks plaintext token; disconnect preserves token; clear_token removes it
	rGet, err := http.Get(admSrv.URL + "/admin/api/ngrok")
	if err != nil {
		t.Fatalf("get ngrok after save: %v", err)
	}
	getRaw, _ := io.ReadAll(rGet.Body)
	rGet.Body.Close()
	if strings.Contains(string(getRaw), tok) {
		t.Fatalf("GET /admin/api/ngrok must never leak plaintext authtoken")
	}

	rDisc := adminRequest(t, http.MethodPost, admSrv.URL+"/admin/api/ngrok/disconnect", nil)
	discRaw, _ := io.ReadAll(rDisc.Body)
	rDisc.Body.Close()
	if rDisc.StatusCode != http.StatusOK || !strings.Contains(string(discRaw), `"has_token":true`) {
		t.Fatalf("disconnect should preserve token: code=%d body=%s", rDisc.StatusCode, string(discRaw))
	}

	rClear := adminRequest(t, http.MethodPut, admSrv.URL+"/admin/api/ngrok", strings.NewReader(`{"enabled":false,"domain":"demo-host.ngrok-free.app","clear_token":true}`))
	clearRaw, _ := io.ReadAll(rClear.Body)
	rClear.Body.Close()
	if rClear.StatusCode != http.StatusOK || !strings.Contains(string(clearRaw), `"has_token":false`) {
		t.Fatalf("clear_token failed: code=%d body=%s", rClear.StatusCode, string(clearRaw))
	}
}

func TestAccessLogsAPIAndSanitization(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	key, err := st.CreateAPIKey("muse-client")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}

	broker := events.NewBroker()
	srvs := New("127.0.0.1:0", "127.0.0.1:0", st, irodori.NewClient(), nil, nil, broker)
	pubSrv := httptest.NewServer(srvs.publicHandlerWithVia("ngrok"))
	defer pubSrv.Close()
	admSrv := httptest.NewServer(srvs.adminHandler())
	defer admSrv.Close()
	defer srvs.Shutdown(context.Background())

	// 1. Suspicious unauthenticated access with invalid secret key
	badKey := "ttsa_super_secret_leaked_attempt_123456"
	req1, _ := http.NewRequest(http.MethodGet, pubSrv.URL+"/api/v1/health", nil)
	req1.Header.Set("X-API-Key", badKey)
	req1.Header.Set("X-Forwarded-For", "203.0.113.10, 10.0.0.1")
	req1.Header.Set("User-Agent", "EvilScanner/1.0")
	r1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("req1: %v", err)
	}
	r1.Body.Close()

	// 2. Suspicious 404 probe (query parameters must not be logged)
	req2, _ := http.NewRequest(http.MethodGet, pubSrv.URL+"/.env?secret=must_not_log", nil)
	r2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("req2: %v", err)
	}
	r2.Body.Close()

	// 3. Valid authenticated health check
	req3, _ := http.NewRequest(http.MethodGet, pubSrv.URL+"/api/v1/health", nil)
	req3.Header.Set("X-API-Key", key.PlainKey)
	r3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatalf("req3: %v", err)
	}
	r3.Body.Close()

	// Verify GET /admin/api/access-logs
	logResp, err := http.Get(admSrv.URL + "/admin/api/access-logs")
	if err != nil {
		t.Fatalf("get access logs: %v", err)
	}
	rawBody, _ := io.ReadAll(logResp.Body)
	logResp.Body.Close()
	if logResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for access logs, got %d", logResp.StatusCode)
	}

	// Plaintext API keys and query secrets must never appear in access logs
	bodyStr := string(rawBody)
	if strings.Contains(bodyStr, key.PlainKey) || strings.Contains(bodyStr, badKey) || strings.Contains(bodyStr, "must_not_log") {
		t.Fatalf("sensitive data leaked into access logs: %s", bodyStr)
	}

	var parsed struct {
		Items   []AccessLogEntry `json:"items"`
		Summary AccessLogSummary `json:"summary"`
	}
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		t.Fatalf("unmarshal access logs: %v", err)
	}
	if parsed.Summary.Total != 3 || parsed.Summary.OK != 1 || parsed.Summary.Suspicious != 2 || parsed.Summary.Unauthorized != 1 || parsed.Summary.NotFound != 1 {
		t.Fatalf("unexpected summary: %+v", parsed.Summary)
	}
	if len(parsed.Items) != 3 || parsed.Items[0].Status != http.StatusOK || parsed.Items[0].Via != "ngrok" {
		t.Fatalf("unexpected newest log entry: %+v", parsed.Items)
	}
	if !strings.Contains(parsed.Items[0].AuthKey, "muse-client") {
		t.Fatalf("expected auth_key name in OK log, got %q", parsed.Items[0].AuthKey)
	}
	if parsed.Items[2].ClientIP != "203.0.113.10" || parsed.Items[2].Reason != "invalid or revoked API key" {
		t.Fatalf("unexpected 401 log entry: %+v", parsed.Items[2])
	}

	// Verify suspicious filter
	susResp, err := http.Get(admSrv.URL + "/admin/api/access-logs?filter=suspicious")
	if err != nil {
		t.Fatalf("get suspicious logs: %v", err)
	}
	var susParsed struct {
		Items []AccessLogEntry `json:"items"`
	}
	_ = json.NewDecoder(susResp.Body).Decode(&susParsed)
	susResp.Body.Close()
	if len(susParsed.Items) != 2 {
		t.Fatalf("expected 2 suspicious logs, got %d", len(susParsed.Items))
	}

	// Verify DELETE requires CSRF header and clears logs
	delNoCSRF, _ := http.NewRequest(http.MethodDelete, admSrv.URL+"/admin/api/access-logs", nil)
	delNoCSRFResp, err := http.DefaultClient.Do(delNoCSRF)
	if err != nil {
		t.Fatalf("delete without csrf: %v", err)
	}
	delNoCSRFResp.Body.Close()
	if delNoCSRFResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF header, got %d", delNoCSRFResp.StatusCode)
	}

	delResp := adminRequest(t, http.MethodDelete, admSrv.URL+"/admin/api/access-logs", nil)
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 clearing access logs, got %d", delResp.StatusCode)
	}

	afterResp, _ := http.Get(admSrv.URL + "/admin/api/access-logs")
	var afterParsed struct {
		Items []AccessLogEntry `json:"items"`
	}
	_ = json.NewDecoder(afterResp.Body).Decode(&afterParsed)
	afterResp.Body.Close()
	if len(afterParsed.Items) != 0 {
		t.Fatalf("expected 0 logs after clear, got %d", len(afterParsed.Items))
	}
}
