package embedded

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CatalogEntry describes a downloadable model or codec decoder supported by irodori-cpu-windows.
type CatalogEntry struct {
	ID           string `json:"id"`
	DisplayName  string `json:"display_name"`
	Description  string `json:"description"`
	Kind         string `json:"kind"` // "model" or "decoder"
	Recommended  bool   `json:"recommended"`
	VoiceCaption bool   `json:"voice_caption"`
	SupportsPDD  bool   `json:"supports_pdd"` // supports w768-48k / w384-48k
	RepoFolder   string `json:"-"`
	SHA256       string `json:"sha256"`
	Filename     string `json:"filename"`
	SizeBytes    int64  `json:"size_bytes"`
}

// ModelStatus combines catalog metadata with local filesystem download state.
type ModelStatus struct {
	CatalogEntry
	Downloaded   bool   `json:"downloaded"`
	PartialBytes int64  `json:"partial_bytes"`
	LocalPath    string `json:"local_path,omitempty"`
}

// Catalog matches tools/models.cpp in AppleNectar/irodori-cpu-windows (v0.2.1-win.3).
var Catalog = []CatalogEntry{
	{
		ID:           "irodori-tts-v5-mf",
		DisplayName:  "Irodori-TTS v5-Small-MF (Q8_0)",
		Description:  "推奨・高速モデル（4ステップ）。普段の読み上げに最適（約 1.65 GB / メモリ約 0.9 GiB）",
		Kind:         "model",
		Recommended:  true,
		VoiceCaption: false,
		SupportsPDD:  false,
		RepoFolder:   "sakasegawa--Irodori-TTS-v5-Small-MF-GGUF",
		SHA256:       "4f490910588f6ca63165a397c822f7435d438830bbcbb68b36682c96b163d507",
		Filename:     "Irodori-TTS-1.3B-MF-v5-Q8_0.gguf",
		SizeBytes:    1647491296,
	},
	{
		ID:           "irodori-tts-v5-pdd4",
		DisplayName:  "Irodori-TTS v5-Small-PDD 4step (Q8_0)",
		Description:  "DeNA蒸留4ステップ版。MF並みの速度で長文精度が高く voice_caption にも対応（約 1.76 GB）",
		Kind:         "model",
		Recommended:  false,
		VoiceCaption: true,
		SupportsPDD:  true,
		RepoFolder:   "sakasegawa--Irodori-TTS-v5-Small-PDD-4step-GGUF",
		SHA256:       "33b87bec3b9bcc7d777b7ecdaebd2b987584883098e119949f9aaf40cb3ad25d",
		Filename:     "Irodori-TTS-1.3B-PDD-4step-v5-Q8_0.gguf",
		SizeBytes:    1759757216,
	},
	{
		ID:           "irodori-tts-v5-pdd2",
		DisplayName:  "Irodori-TTS v5-Small-PDD 2step (Q8_0)",
		Description:  "DeNA蒸留2ステップ超高速版。短い通知の生成速度最優先向け（約 1.76 GB）",
		Kind:         "model",
		Recommended:  false,
		VoiceCaption: true,
		SupportsPDD:  true,
		RepoFolder:   "sakasegawa--Irodori-TTS-v5-Small-PDD-2step-GGUF",
		SHA256:       "de80a83609274d9808ea59ddcafdf5ec6208b5e7c73aa273493a7b4250f59976",
		Filename:     "Irodori-TTS-1.3B-PDD-2step-v5-Q8_0.gguf",
		SizeBytes:    1759669920,
	},
	{
		ID:           "irodori-tts-v5",
		DisplayName:  "Irodori-TTS v5-Small フル版 (Q8_0)",
		Description:  "高品質40ステップ版。voice_caption による声づくり向け（約 1.66 GB / 生成時間は長め）",
		Kind:         "model",
		Recommended:  false,
		VoiceCaption: true,
		SupportsPDD:  false,
		RepoFolder:   "sakasegawa--Irodori-TTS-v5-Small-GGUF",
		SHA256:       "b7e32a22df96c0de6c720b8f1fefcb44e4f4f2660e8e55d1ca310e703ac6cda7",
		Filename:     "Irodori-TTS-1.3B-v5-Q8_0.gguf",
		SizeBytes:    1658369632,
	},
	{
		ID:           "fast-24k",
		DisplayName:  "Fast Decoder (fast-24k)",
		Description:  "オプションの高速24kHzデコーダ（約 37 MB）。全モデルで大幅な高速化が可能",
		Kind:         "decoder",
		Recommended:  false,
		VoiceCaption: false,
		SupportsPDD:  false,
		RepoFolder:   "Aratako--Semantic-DACVAE-Japanese-32dim-Fast-Decoder",
		SHA256:       "33e334342605e2ae3374aea0a0da0b47a51da34c9f883fe07278762a8584db35",
		Filename:     "fast-24k.gguf",
		SizeBytes:    36979464,
	},
}

// FindCatalogEntry looks up a known model or decoder ID.
func FindCatalogEntry(id string) (CatalogEntry, bool) {
	key := strings.TrimSpace(id)
	// Strip optional :q8_0 suffix so users passing explicit quantization still match.
	key = strings.TrimSuffix(key, ":q8_0")
	for _, entry := range Catalog {
		if entry.ID == key {
			return entry, true
		}
	}
	return CatalogEntry{}, false
}

// ModelFilePath returns the expected on-disk path inside modelsDir for a catalog entry.
func ModelFilePath(modelsDir string, entry CatalogEntry) string {
	return filepath.Join(modelsDir, entry.RepoFolder, entry.SHA256, entry.Filename)
}

// InspectModels checks download status for every entry in Catalog.
func InspectModels(modelsDir string) []ModelStatus {
	out := make([]ModelStatus, 0, len(Catalog))
	for _, entry := range Catalog {
		p := ModelFilePath(modelsDir, entry)
		ms := ModelStatus{
			CatalogEntry: entry,
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Size() > 0 {
			ms.Downloaded = true
			ms.LocalPath = p
		} else if pst, perr := os.Stat(p + ".part"); perr == nil && !pst.IsDir() {
			ms.PartialBytes = pst.Size()
		}
		out = append(out, ms)
	}
	return out
}

// IsModelDownloaded reports whether a known catalog model/decoder ID exists locally.
func IsModelDownloaded(modelsDir, modelID string) bool {
	entry, ok := FindCatalogEntry(strings.TrimSpace(modelID))
	if !ok {
		return false
	}
	p := ModelFilePath(modelsDir, entry)
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Size() > 0
}

// DeleteModel removes the downloaded model file and any partial download file.
func DeleteModel(modelsDir, modelID string) error {
	entry, ok := FindCatalogEntry(modelID)
	if !ok {
		return fmt.Errorf("unknown model ID: %s", modelID)
	}
	p := ModelFilePath(modelsDir, entry)
	_ = os.Remove(p + ".part")
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete model file: %w", err)
	}
	// Best-effort cleanup of empty parent directories.
	_ = os.Remove(filepath.Dir(p))
	_ = os.Remove(filepath.Dir(filepath.Dir(p)))
	return nil
}
