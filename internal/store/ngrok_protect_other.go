//go:build !windows

package store

import (
	"encoding/base64"
	"errors"
	"strings"
)

const ngrokRawPrefix = "raw:"

func protectNgrokToken(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("empty ngrok authtoken")
	}
	return ngrokRawPrefix + base64.StdEncoding.EncodeToString(raw), nil
}

func unprotectNgrokToken(stored string) ([]byte, error) {
	if !strings.HasPrefix(stored, ngrokRawPrefix) {
		return nil, errors.New("unsupported ngrok token storage format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, ngrokRawPrefix))
	if err != nil || len(raw) == 0 {
		return nil, errors.New("corrupted ngrok token")
	}
	return raw, nil
}
