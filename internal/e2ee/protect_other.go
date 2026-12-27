//go:build !windows

package e2ee

import (
	"encoding/base64"
	"errors"
	"strings"
)

const rawPrefix = "raw:"

// ProtectPrivateKey encodes raw private key bytes on non-Windows platforms.
func ProtectPrivateKey(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("empty private key")
	}
	return rawPrefix + base64.StdEncoding.EncodeToString(raw), nil
}

// UnprotectPrivateKey decodes raw private key bytes on non-Windows platforms.
func UnprotectPrivateKey(stored string) ([]byte, error) {
	if !strings.HasPrefix(stored, rawPrefix) {
		return nil, errors.New("unsupported private key storage format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, rawPrefix))
	if err != nil || len(raw) == 0 {
		return nil, errors.New("corrupted private key")
	}
	return raw, nil
}
