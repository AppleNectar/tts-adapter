package server

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"tts-adapter/internal/events"
)

const maxAccessLogEntries = 500

// AccessLogEntry is a sanitized, memory-bounded record of an external API request.
// Plaintext API keys, request bodies, query values, and decrypted TTS text are never stored.
type AccessLogEntry struct {
	ID         int64  `json:"id"`
	Timestamp  string `json:"timestamp"`
	Via        string `json:"via"` // "ngrok" | "relay" | "local"
	Method     string `json:"method"`
	Path       string `json:"path"`
	Status     int    `json:"status"`
	DurationMs int64  `json:"duration_ms"`
	ClientIP   string `json:"client_ip"`
	UserAgent  string `json:"user_agent,omitempty"`
	AuthKey    string `json:"auth_key,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Suspicious bool   `json:"suspicious"`
}

type AccessLogSummary struct {
	Total        int `json:"total"`
	OK           int `json:"ok"`
	Suspicious   int `json:"suspicious"`
	Unauthorized int `json:"unauthorized"`
	NotFound     int `json:"not_found"`
	RateLimited  int `json:"rate_limited"`
}

type accessLogStore struct {
	mu      sync.RWMutex
	entries []AccessLogEntry
	nextID  int64
	broker  *events.Broker
}

func newAccessLogStore(broker *events.Broker) *accessLogStore {
	return &accessLogStore{
		entries: make([]AccessLogEntry, 0, maxAccessLogEntries),
		broker:  broker,
	}
}

func (a *accessLogStore) Record(e AccessLogEntry) AccessLogEntry {
	e.Via = sanitizeLogText(e.Via, 16)
	if e.Via == "" {
		e.Via = "local"
	}
	e.Method = sanitizeLogText(e.Method, 16)
	e.Path = sanitizeLogText(e.Path, 160)
	e.ClientIP = sanitizeLogText(e.ClientIP, 64)
	e.UserAgent = sanitizeLogText(e.UserAgent, 120)
	e.AuthKey = sanitizeLogText(e.AuthKey, 96)
	e.Reason = sanitizeLogText(e.Reason, 120)
	if e.Timestamp == "" {
		e.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	e.Suspicious = isSuspiciousStatus(e.Status)

	a.mu.Lock()
	a.nextID++
	e.ID = a.nextID
	if len(a.entries) >= maxAccessLogEntries {
		copy(a.entries, a.entries[1:])
		a.entries[len(a.entries)-1] = e
	} else {
		a.entries = append(a.entries, e)
	}
	a.mu.Unlock()

	if a.broker != nil {
		a.broker.Publish("access_log", e)
	}
	return e
}

func (a *accessLogStore) List(filter, via, query string) ([]AccessLogEntry, AccessLogSummary) {
	a.mu.RLock()
	snap := make([]AccessLogEntry, len(a.entries))
	copy(snap, a.entries)
	a.mu.RUnlock()

	var summary AccessLogSummary
	summary.Total = len(snap)
	for _, e := range snap {
		if e.Suspicious {
			summary.Suspicious++
		} else if e.Status >= 200 && e.Status < 300 {
			summary.OK++
		}
		switch e.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			summary.Unauthorized++
		case http.StatusNotFound:
			summary.NotFound++
		case http.StatusTooManyRequests:
			summary.RateLimited++
		}
	}

	filter = strings.ToLower(strings.TrimSpace(filter))
	via = strings.ToLower(strings.TrimSpace(via))
	q := strings.ToLower(strings.TrimSpace(query))

	// Return newest first
	out := make([]AccessLogEntry, 0, len(snap))
	for i := len(snap) - 1; i >= 0; i-- {
		e := snap[i]
		if filter == "suspicious" && !e.Suspicious {
			continue
		}
		if filter == "ok" && !(e.Status >= 200 && e.Status < 300) {
			continue
		}
		if via != "" && via != "all" && !strings.EqualFold(e.Via, via) {
			continue
		}
		if q != "" {
			hay := strings.ToLower(e.Method + " " + e.Path + " " + e.ClientIP + " " + e.AuthKey + " " + e.Reason + " " + e.UserAgent)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, e)
	}
	return out, summary
}

func (a *accessLogStore) Clear() {
	a.mu.Lock()
	a.entries = a.entries[:0]
	a.mu.Unlock()
	if a.broker != nil {
		a.broker.Publish("access_logs_cleared", map[string]bool{"cleared": true})
	}
}

func isSuspiciousStatus(status int) bool {
	return status >= 400 && status < 500
}

func sanitizeLogText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), maxLen))
	count := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		b.WriteRune(r)
		count++
		if count >= maxLen {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

type accessLogContextKey struct{}

type accessLogMeta struct {
	authKey string
	reason  string
}

func setAccessLogAuthKey(r *http.Request, name, prefix string) {
	if meta, ok := r.Context().Value(accessLogContextKey{}).(*accessLogMeta); ok && meta != nil {
		if prefix != "" {
			meta.authKey = name + " (" + prefix + ")"
		} else {
			meta.authKey = name
		}
	}
}

func setAccessLogReason(r *http.Request, reason string) {
	if meta, ok := r.Context().Value(accessLogContextKey{}).(*accessLogMeta); ok && meta != nil {
		meta.reason = reason
	}
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func extractDisplayClientIP(r *http.Request, via string) string {
	// Display-only best-effort client IP (never used for authorization or rate limiting).
	if via == "ngrok" {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			first, _, _ := strings.Cut(xff, ",")
			if ip := strings.TrimSpace(first); ip != "" {
				return ip
			}
		}
	}
	if via == "relay" {
		return "cloudflare-relay"
	}
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (s *Servers) wrapAccessLog(via string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		meta := &accessLogMeta{}
		ctx := context.WithValue(r.Context(), accessLogContextKey{}, meta)
		req := r.WithContext(ctx)

		cw := &statusCaptureWriter{
			ResponseWriter: w,
			status:         http.StatusOK,
		}
		next.ServeHTTP(cw, req)

		if s.accessLogs != nil {
			reason := meta.reason
			if reason == "" && cw.status == http.StatusNotFound {
				reason = "not found"
			}
			s.accessLogs.Record(AccessLogEntry{
				Timestamp:  start.UTC().Format(time.RFC3339),
				Via:        via,
				Method:     r.Method,
				Path:       r.URL.Path,
				Status:     cw.status,
				DurationMs: time.Since(start).Milliseconds(),
				ClientIP:   extractDisplayClientIP(r, via),
				UserAgent:  r.UserAgent(),
				AuthKey:    meta.authKey,
				Reason:     reason,
			})
		}
	})
}
