package embedded

import (
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

//go:embed bin/*
var payloadFS embed.FS

const (
	embeddedGzPath   = "bin/irodori-cpu-windows.exe.gz"
	embeddedMetaPath = "bin/meta.json"
	extractedExeName = "irodori-cpu-windows.exe"
)

// ErrBinaryNotEmbedded is returned when tts-adapter was built without running scripts/fetch-irodori.ps1
// and no manually placed binary exists in data/bin.
var ErrBinaryNotEmbedded = errors.New("embedded irodori-cpu-windows binary is not bundled in this build (run scripts/fetch-irodori.ps1 and rebuild, or place irodori-cpu-windows.exe in data/bin)")

// PayloadMeta describes the bundled irodori-cpu-windows binary.
type PayloadMeta struct {
	Repo      string `json:"repo"`
	Version   string `json:"version"`
	Asset     string `json:"asset"`
	ZipSHA256 string `json:"zip_sha256"`
	ExeSHA256 string `json:"exe_sha256"`
	ExeSize   int64  `json:"exe_size"`
	GzSize    int64  `json:"gz_size"`
}

// HasEmbeddedBinary reports whether a compressed irodori-cpu-windows.exe payload is embedded in this build.
func HasEmbeddedBinary() bool {
	info, err := payloadFS.Open(embeddedGzPath)
	if err != nil {
		return false
	}
	defer info.Close()
	st, err := info.Stat()
	return err == nil && st.Size() > 0
}

// GetPayloadMeta returns metadata for the embedded binary, if present.
func GetPayloadMeta() (PayloadMeta, bool) {
	raw, err := payloadFS.ReadFile(embeddedMetaPath)
	if err != nil {
		return PayloadMeta{}, false
	}
	var m PayloadMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return PayloadMeta{}, false
	}
	return m, m.Version != ""
}

// ExtractBinary ensures irodori-cpu-windows.exe is extracted inside binDir and verified.
// If the binary is not embedded (e.g. local dev build without fetch script), it falls back to
// an existing binDir/irodori-cpu-windows.exe if present.
func ExtractBinary(binDir string) (string, PayloadMeta, error) {
	absBinDir, err := filepath.Abs(binDir)
	if err != nil {
		return "", PayloadMeta{}, fmt.Errorf("resolve bin dir: %w", err)
	}
	if err := os.MkdirAll(absBinDir, 0o755); err != nil {
		return "", PayloadMeta{}, fmt.Errorf("create bin dir: %w", err)
	}

	targetPath := filepath.Join(absBinDir, extractedExeName)
	meta, hasMeta := GetPayloadMeta()

	if !HasEmbeddedBinary() {
		if st, statErr := os.Stat(targetPath); statErr == nil && !st.IsDir() && st.Size() > 0 {
			return targetPath, PayloadMeta{Version: "external-local"}, nil
		}
		return "", PayloadMeta{}, ErrBinaryNotEmbedded
	}

	// Fast path: already extracted and matches expected SHA-256.
	if hasMeta && meta.ExeSHA256 != "" {
		if ok, _ := verifyFileSHA256(targetPath, meta.ExeSHA256); ok {
			return targetPath, meta, nil
		}
	}

	gzFile, err := payloadFS.Open(embeddedGzPath)
	if err != nil {
		return "", meta, fmt.Errorf("open embedded binary: %w", err)
	}
	defer gzFile.Close()

	gzReader, err := gzip.NewReader(gzFile)
	if err != nil {
		return "", meta, fmt.Errorf("init gzip reader: %w", err)
	}
	defer gzReader.Close()

	out, err := os.CreateTemp(absBinDir, "irodori-extract-*.tmp")
	if err != nil {
		return "", meta, fmt.Errorf("create temp binary: %w", err)
	}
	tmpPath := out.Name()
	_ = out.Chmod(0o755)

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, hasher), gzReader); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return "", meta, fmt.Errorf("extract embedded binary: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", meta, fmt.Errorf("close extracted binary: %w", err)
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if hasMeta && meta.ExeSHA256 != "" && !strings.EqualFold(actualSHA, meta.ExeSHA256) {
		_ = os.Remove(tmpPath)
		return "", meta, fmt.Errorf("extracted binary SHA-256 mismatch: expected %s, got %s", meta.ExeSHA256, actualSHA)
	}

	// On Windows, os.Rename fails if destination exists; remove old file first.
	_ = os.Remove(targetPath)
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", meta, fmt.Errorf("install extracted binary: %w", err)
	}

	return targetPath, meta, nil
}

func verifyFileSHA256(path, expected string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expected), nil
}
