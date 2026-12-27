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

const ngrokDPAPIPrefix = "dpapi:"

var ngrokDPAPIEntropy = []byte("tts-adapter:ngrok:dpapi:v1")

func protectNgrokToken(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("empty ngrok authtoken")
	}
	inBlob := windows.DataBlob{
		Size: uint32(len(raw)),
		Data: &raw[0],
	}
	entropyBlob := windows.DataBlob{
		Size: uint32(len(ngrokDPAPIEntropy)),
		Data: &ngrokDPAPIEntropy[0],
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
		return "", fmt.Errorf("dpapi protect ngrok token: %w", err)
	}
	if outBlob.Data != nil {
		defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.Data)))
	}
	if outBlob.Size == 0 || outBlob.Data == nil {
		return "", errors.New("dpapi returned empty output")
	}
	protected := make([]byte, outBlob.Size)
	copy(protected, unsafe.Slice(outBlob.Data, outBlob.Size))
	return ngrokDPAPIPrefix + base64.StdEncoding.EncodeToString(protected), nil
}

func unprotectNgrokToken(stored string) ([]byte, error) {
	if !strings.HasPrefix(stored, ngrokDPAPIPrefix) {
		return nil, errors.New("unsupported ngrok token storage format")
	}
	cipherBytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, ngrokDPAPIPrefix))
	if err != nil || len(cipherBytes) == 0 {
		return nil, errors.New("corrupted protected ngrok token")
	}
	inBlob := windows.DataBlob{
		Size: uint32(len(cipherBytes)),
		Data: &cipherBytes[0],
	}
	entropyBlob := windows.DataBlob{
		Size: uint32(len(ngrokDPAPIEntropy)),
		Data: &ngrokDPAPIEntropy[0],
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
		return nil, fmt.Errorf("dpapi unprotect ngrok token: %w", err)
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
