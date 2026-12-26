package embedded

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestValidateVoiceName(t *testing.T) {
	valid := []string{"myvoice", "voice_1", "Speaker-02", "a"}
	for _, v := range valid {
		if got, err := ValidateVoiceName(v); err != nil || got != v {
			t.Errorf("ValidateVoiceName(%q) = (%q, %v), want valid", v, got, err)
		}
	}
	invalid := []string{"", "none", "NONE", "../evil", "bad/name", "-starts-dash", "has space", "日本語"}
	for _, v := range invalid {
		if _, err := ValidateVoiceName(v); err == nil {
			t.Errorf("ValidateVoiceName(%q) unexpectedly succeeded", v)
		}
	}
}

func TestCatalogInspection(t *testing.T) {
	modelsDir := t.TempDir()
	entry, ok := FindCatalogEntry("irodori-tts-v5-mf")
	if !ok {
		t.Fatal("expected irodori-tts-v5-mf in catalog")
	}
	if IsModelDownloaded(modelsDir, entry.ID) {
		t.Fatal("model should not be marked downloaded yet")
	}

	target := ModelFilePath(modelsDir, entry)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(target+".part", []byte("partial"), 0o644); err != nil {
		t.Fatalf("write part: %v", err)
	}
	statuses := InspectModels(modelsDir)
	if statuses[0].Downloaded || statuses[0].PartialBytes != 7 {
		t.Fatalf("unexpected partial status: %+v", statuses[0])
	}

	if err := os.WriteFile(target, []byte("complete"), 0o644); err != nil {
		t.Fatalf("write model: %v", err)
	}
	if !IsModelDownloaded(modelsDir, entry.ID) {
		t.Fatal("expected model to be marked downloaded")
	}

	if err := DeleteModel(modelsDir, entry.ID); err != nil {
		t.Fatalf("DeleteModel: %v", err)
	}
	if IsModelDownloaded(modelsDir, entry.ID) {
		t.Fatal("expected model to be removed after DeleteModel")
	}
}

func TestListVoicesAndExtractFallback(t *testing.T) {
	dataDir := t.TempDir()
	mgr, err := NewManager(dataDir, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	if err := os.WriteFile(filepath.Join(mgr.VoicesDir(), "alice.voice.gguf"), []byte("gguf"), 0o644); err != nil {
		t.Fatalf("write voice: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mgr.VoicesDir(), "bob.gguf"), []byte("gguf"), 0o644); err != nil {
		t.Fatalf("write voice 2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mgr.VoicesDir(), "ignore.txt"), []byte("txt"), 0o644); err != nil {
		t.Fatalf("write txt: %v", err)
	}

	voices, err := mgr.ListVoices()
	if err != nil {
		t.Fatalf("ListVoices: %v", err)
	}
	if len(voices) != 2 || voices[0].Name != "alice" || voices[1].Name != "bob" {
		t.Fatalf("unexpected voices: %+v", voices)
	}

	if err := mgr.DeleteVoice("alice"); err != nil {
		t.Fatalf("DeleteVoice: %v", err)
	}
	voices, _ = mgr.ListVoices()
	if len(voices) != 1 || voices[0].Name != "bob" {
		t.Fatalf("unexpected voices after delete: %+v", voices)
	}
}

func TestImportVoiceGGUF(t *testing.T) {
	mgr, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	// Non-GGUF data must be rejected.
	if _, err := mgr.ImportVoiceGGUF("myvoice", []byte("not-a-gguf-file-at-all")); err == nil {
		t.Fatal("expected error for non-GGUF payload")
	}

	// Valid GGUF header should be saved as <name>.voice.gguf and listed cleanly.
	payload := append([]byte("GGUF"), make([]byte, 32)...)
	info, err := mgr.ImportVoiceGGUF("myvoice", payload)
	if err != nil {
		t.Fatalf("ImportVoiceGGUF: %v", err)
	}
	if info.Name != "myvoice" || info.FileName != "myvoice.voice.gguf" || info.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected voice info: %+v", info)
	}
}

func TestLogBufferRing(t *testing.T) {
	lb := newLogBuffer(3, nil)
	lb.Add("server", "line1")
	lb.Add("server", "line2")
	lb.Add("server", "line3")
	lb.Add("server", "line4")

	got := lb.List()
	if len(got) != 3 || got[0].Line != "line2" || got[2].Line != "line4" {
		t.Fatalf("unexpected ring buffer entries: %+v", got)
	}
}

func TestExtractAndRunEmbeddedBinary(t *testing.T) {
	if !HasEmbeddedBinary() {
		t.Skip("embedded binary not fetched in this workspace; run scripts/fetch-irodori.ps1 to enable")
	}

	binDir := t.TempDir()
	binPath, meta, err := ExtractBinary(binDir)
	if err != nil {
		t.Fatalf("ExtractBinary (1st): %v", err)
	}
	if meta.Version == "" || meta.ExeSHA256 == "" {
		t.Fatalf("expected populated metadata, got %+v", meta)
	}

	// Second call should hit the SHA-256 fast path cleanly.
	binPath2, _, err := ExtractBinary(binDir)
	if err != nil || binPath2 != binPath {
		t.Fatalf("ExtractBinary (2nd): path=%q err=%v", binPath2, err)
	}

	cmd := exec.Command(binPath, "--help")
	configureHiddenCommand(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running extracted irodori-cpu-windows.exe --help failed: %v\noutput: %s", err, string(out))
	}
}
