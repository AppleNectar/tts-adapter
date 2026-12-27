package ngroktunnel

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

const (
	MinAuthtokenLen = 16
	MaxAuthtokenLen = 512
)

var (
	domainLabelRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	jobPathRE     = regexp.MustCompile(`^/api/v1/jobs/[A-Za-z0-9._-]{1,64}$`)
)

// NormalizeAndValidateDomain validates an optional ngrok static/custom domain.
// An empty string is allowed (ngrok assigns a default/ephemeral URL).
// If the user pastes a full https:// URL, the hostname is extracted and normalized.
func NormalizeAndValidateDomain(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}

	// Allow pasting full https://domain/ URL from ngrok dashboard for convenience.
	candidate := trimmed
	if strings.Contains(candidate, "://") {
		u, err := url.Parse(candidate)
		if err != nil {
			return "", errors.New("固定ドメインの形式が正しくありません（例: xxxx.ngrok-free.app）")
		}
		if !strings.EqualFold(u.Scheme, "https") {
			return "", errors.New("固定ドメインは https:// またはドメイン名のみ入力してください")
		}
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || u.Port() != "" {
			return "", errors.New("固定ドメインにはドメイン名のみ入力してください（例: xxxx.ngrok-free.app）")
		}
		candidate = u.Hostname()
	} else {
		candidate = strings.TrimSuffix(candidate, "/")
	}

	host := strings.ToLower(strings.TrimSpace(candidate))
	if host == "" || len(host) > 253 {
		return "", errors.New("固定ドメインの形式が正しくありません")
	}
	if strings.ContainsAny(host, "/:?#@ \t\r\n") {
		return "", errors.New("固定ドメインにはドメイン名のみ入力してください（例: xxxx.ngrok-free.app）")
	}
	if net.ParseIP(host) != nil {
		return "", errors.New("固定ドメインに IP アドレスは指定できません")
	}
	if !strings.Contains(host, ".") ||
		host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") {
		return "", errors.New("ローカル向けのアドレスは固定ドメインに指定できません")
	}

	labels := strings.Split(host, ".")
	for _, lbl := range labels {
		if !domainLabelRE.MatchString(lbl) {
			return "", errors.New("固定ドメインに使用できない文字が含まれています")
		}
	}
	return host, nil
}

// ValidateAuthtoken checks basic format and length of an ngrok Authtoken.
func ValidateAuthtoken(token string) error {
	t := strings.TrimSpace(token)
	if len(t) < MinAuthtokenLen {
		return fmt.Errorf("ngrok の Authtoken が短すぎます（%d 文字以上）", MinAuthtokenLen)
	}
	if len(t) > MaxAuthtokenLen {
		return fmt.Errorf("ngrok の Authtoken が長すぎます（最大 %d 文字）", MaxAuthtokenLen)
	}
	if strings.ContainsAny(t, " \t\r\n") {
		return errors.New("ngrok の Authtoken に空白や改行を含めることはできません")
	}
	return nil
}

func isAllowedPublicRoute(method, path string) bool {
	if method == "GET" && (path == "/api/v1/health" || jobPathRE.MatchString(path)) {
		return true
	}
	if method == "POST" && path == "/api/v1/speak" {
		return true
	}
	return false
}
