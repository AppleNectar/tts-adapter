//go:build !windows

package store

import (
	"encoding/base64"
	"errors"
	"strings"
)

const relayRawPrefix = "raw:"

func protectRelayToken(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("empty relay token")
	}
	return relayRawPrefix + base64.StdEncoding.EncodeToString(raw), nil
}

func unprotectRelayToken(stored string) ([]byte, error) {
	if !strings.HasPrefix(stored, relayRawPrefix) {
		return nil, errors.New("unsupported relay token storage format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, relayRawPrefix))
	if err != nil || len(raw) == 0 {
		return nil, errors.New("corrupted relay token")
	}
	return raw, nil
}
