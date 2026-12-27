package relay

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const (
	ProtocolVersion    = "1"
	MinRelayTokenLen   = 16
	MaxBodyBytes       = 64 * 1024
	MaxWSMessageBytes  = 128 * 1024
	MaxInFlight        = 16
)

var (
	jobPathRE = regexp.MustCompile(`^/api/v1/jobs/[A-Za-z0-9._-]{1,64}$`)
)

// ValidateRelayURL validates and normalizes a user-configured Cloudflare Workers relay URL.
// Only HTTPS public hostnames without path, query, fragment, or userinfo are permitted to prevent SSRF.
func ValidateRelayURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("接続窓口の URL を入力してください")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("URL の形式が正しくありません: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("接続窓口の URL は https:// で始まる必要があります")
	}
	if u.User != nil {
		return "", errors.New("URL にユーザー名やパスワードを含めることはできません")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("URL に ? や # 以降の文字を含めることはできません")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("URL には https://...workers.dev までのアドレスのみ入力してください")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", errors.New("URL にホスト名がありません")
	}
	if net.ParseIP(host) != nil {
		return "", errors.New("IP アドレスは指定できません（https://...workers.dev などの URL を入力してください）")
	}
	if !strings.Contains(host, ".") ||
		host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") {
		return "", errors.New("ローカル向けのアドレスは指定できません")
	}

	normalized := "https://" + strings.ToLower(u.Host)
	return normalized, nil
}

// ValidateRelayToken checks minimum strength requirements for RELAY_TOKEN.
func ValidateRelayToken(token string) error {
	t := strings.TrimSpace(token)
	if len(t) < MinRelayTokenLen {
		return fmt.Errorf("接続用パスワードは %d 文字以上にしてください", MinRelayTokenLen)
	}
	if len(t) > 512 {
		return errors.New("接続用パスワードが長すぎます（最大 512 文字）")
	}
	if strings.ContainsAny(t, "\r\n \t") {
		return errors.New("接続用パスワードに空白や改行を含めることはできません")
	}
	return nil
}

// GenerateRelayToken generates a cryptographically secure random relay token (ttsr_ + 43 base64url chars).
func GenerateRelayToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return "ttsr_" + base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

// isAllowedRelayRoute enforces the exact public API route allowlist on the adapter side as defense-in-depth.
func isAllowedRelayRoute(method, path string) bool {
	switch method {
	case http.MethodGet:
		return path == "/api/v1/health" || jobPathRE.MatchString(path)
	case http.MethodPost:
		return path == "/api/v1/speak"
	default:
		return false
	}
}

func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// Block CGNAT 100.64.0.0/10
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return false
		}
		if ip4[0] == 0 || ip4[0] >= 240 {
			return false
		}
	}
	return true
}
