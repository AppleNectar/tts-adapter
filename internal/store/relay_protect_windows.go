//go:build windows

package store

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const relayDPAPIPrefix = "dpapi:"

var relayDPAPIEntropy = []byte("tts-adapter:relay:dpapi:v1")

func protectRelayToken(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("empty relay token")
	}
	inBlob := windows.DataBlob{
		Size: uint32(len(raw)),
		Data: &raw[0],
	}
	entropyBlob := windows.DataBlob{
		Size: uint32(len(relayDPAPIEntropy)),
		Data: &relayDPAPIEntropy[0],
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
		return "", fmt.Errorf("dpapi protect relay token: %w", err)
	}
	if outBlob.Data != nil {
		defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))
	}
	if outBlob.Size == 0 || outBlob.Data == nil {
		return "", errors.New("dpapi returned empty output")
	}
	protected := make([]byte, outBlob.Size)
	copy(protected, unsafe.Slice(outBlob.Data, outBlob.Size))
	return relayDPAPIPrefix + base64.StdEncoding.EncodeToString(protected), nil
}

func unprotectRelayToken(stored string) ([]byte, error) {
	if !strings.HasPrefix(stored, relayDPAPIPrefix) {
		return nil, errors.New("unsupported relay token storage format")
	}
	cipherBytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, relayDPAPIPrefix))
	if err != nil || len(cipherBytes) == 0 {
		return nil, errors.New("corrupted protected relay token")
	}
	inBlob := windows.DataBlob{
		Size: uint32(len(cipherBytes)),
		Data: &cipherBytes[0],
	}
	entropyBlob := windows.DataBlob{
		Size: uint32(len(relayDPAPIEntropy)),
		Data: &relayDPAPIEntropy[0],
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
		return nil, fmt.Errorf("dpapi unprotect relay token: %w", err)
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
