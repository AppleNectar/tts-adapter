//go:build windows

package e2ee

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const dpapiPrefix = "dpapi:"

var dpapiEntropy = []byte("tts-adapter:e2ee:dpapi:v1")

// ProtectPrivateKey encrypts raw private key bytes using Windows DPAPI (CurrentUser scope).
func ProtectPrivateKey(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("empty private key")
	}
	inBlob := windows.DataBlob{
		Size: uint32(len(raw)),
		Data: &raw[0],
	}
	entropyBlob := windows.DataBlob{
		Size: uint32(len(dpapiEntropy)),
		Data: &dpapiEntropy[0],
	}
	var outBlob windows.DataBlob
	err := windows.CryptProtectData(
		&inBlob,
		nil,
		&entropyBlob,
		0,
		nil,
		windows.CRYPTPROTECT_UI_FORBIDDEN,
		&outBlob,
	)
	if err != nil {
		return "", fmt.Errorf("dpapi protect: %w", err)
	}
	if outBlob.Data != nil {
		defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))
	}
	if outBlob.Size == 0 || outBlob.Data == nil {
		return "", errors.New("dpapi returned empty output")
	}

	protected := make([]byte, outBlob.Size)
	copy(protected, unsafe.Slice(outBlob.Data, outBlob.Size))
	return dpapiPrefix + base64.StdEncoding.EncodeToString(protected), nil
}

// UnprotectPrivateKey decrypts a Windows DPAPI-protected private key string.
func UnprotectPrivateKey(stored string) ([]byte, error) {
	if !strings.HasPrefix(stored, dpapiPrefix) {
		return nil, errors.New("unsupported private key storage format")
	}
	cipherBytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, dpapiPrefix))
	if err != nil || len(cipherBytes) == 0 {
		return nil, errors.New("corrupted protected private key")
	}
	inBlob := windows.DataBlob{
		Size: uint32(len(cipherBytes)),
		Data: &cipherBytes[0],
	}
	entropyBlob := windows.DataBlob{
		Size: uint32(len(dpapiEntropy)),
		Data: &dpapiEntropy[0],
	}
	var outBlob windows.DataBlob
	err = windows.CryptUnprotectData(
		&inBlob,
		nil,
		&entropyBlob,
		0,
		nil,
		windows.CRYPTPROTECT_UI_FORBIDDEN,
		&outBlob,
	)
	if err != nil {
		return nil, fmt.Errorf("dpapi unprotect: %w", err)
	}
	if outBlob.Data != nil {
		defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))
	}
	if outBlob.Size == 0 || outBlob.Data == nil {
		return nil, errors.New("dpapi returned empty plaintext")
	}

	raw := make([]byte, outBlob.Size)
	copy(raw, unsafe.Slice(outBlob.Data, outBlob.Size))
	return raw, nil
}
