package irodori

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxAudioResponseBytes = 64 * 1024 * 1024 // 64MB

var ErrInvalidBaseURL = errors.New("invalid base URL: only http and https URLs with a host are allowed")

// ValidateBaseURL checks that raw is a valid http(s) URL with a non-empty host.
func ValidateBaseURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ErrInvalidBaseURL
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidBaseURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ErrInvalidBaseURL
	}
	if u.Host == "" {
		return ErrInvalidBaseURL
	}
	return nil
}

type Client struct {
	synthHTTP  *http.Client
	healthHTTP *http.Client
}

func NewClient() *Client {
	return &Client{
		synthHTTP: &http.Client{
			Timeout: 3 * time.Minute,
		},
		healthHTTP: &http.Client{
			Timeout: 3 * time.Second,
		},
	}
}

type SpeechRequest struct {
	Model          string `json:"model"`
	Input          string `json:"input"`
	Voice          string `json:"voice"`
	ResponseFormat string `json:"response_format,omitempty"`
}

type HealthResult struct {
	BaseURL    string   `json:"base_url"`
	Reachable  bool     `json:"reachable"`
	StatusCode int      `json:"status_code,omitempty"`
	LatencyMs  int64    `json:"latency_ms"`
	Models     []string `json:"models,omitempty"`
	Detail     string   `json:"detail"`
}

func speechEndpoint(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(b, "/v1") {
		return b + "/audio/speech"
	}
	return b + "/v1/audio/speech"
}

func modelsEndpoint(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(b, "/v1") {
		return b + "/models"
	}
	return b + "/v1/models"
}

// Synthesize calls irodori-cpu's OpenAI-compatible /v1/audio/speech endpoint and returns raw WAV bytes.
func (c *Client) Synthesize(ctx context.Context, baseURL string, req SpeechRequest) ([]byte, error) {
	return c.SynthesizeWithKey(ctx, baseURL, "", req)
}

// SynthesizeWithKey calls /v1/audio/speech with an optional Bearer API key.
func (c *Client) SynthesizeWithKey(ctx context.Context, baseURL, apiKey string, req SpeechRequest) ([]byte, error) {
	if err := ValidateBaseURL(baseURL); err != nil {
		return nil, err
	}
	if req.ResponseFormat == "" {
		req.ResponseFormat = "wav"
	}
	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal speech request: %w", err)
	}

	endpoint := speechEndpoint(baseURL)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(apiKey) != "" {
		httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}

	resp, err := c.synthHTTP.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("request irodori-cpu (%s): %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("irodori-cpu returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	limited := io.LimitReader(resp.Body, maxAudioResponseBytes+1)
	audio, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read audio response: %w", err)
	}
	if len(audio) > maxAudioResponseBytes {
		return nil, fmt.Errorf("irodori-cpu audio response exceeds %d bytes limit", maxAudioResponseBytes)
	}
	if len(audio) == 0 {
		return nil, fmt.Errorf("irodori-cpu returned empty audio body")
	}
	return audio, nil
}

// CheckHealth probes irodori-cpu for connectivity and optionally extracts available models.
func (c *Client) CheckHealth(ctx context.Context, baseURL string) HealthResult {
	return c.CheckHealthWithKey(ctx, baseURL, "")
}

// CheckHealthWithKey probes /v1/models with an optional Bearer API key.
func (c *Client) CheckHealthWithKey(ctx context.Context, baseURL, apiKey string) HealthResult {
	start := time.Now()
	res := HealthResult{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
	}
	if err := ValidateBaseURL(baseURL); err != nil {
		res.Detail = err.Error()
		res.LatencyMs = time.Since(start).Milliseconds()
		return res
	}
	endpoint := modelsEndpoint(baseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		res.Detail = fmt.Sprintf("invalid url: %v", err)
		res.LatencyMs = time.Since(start).Milliseconds()
		return res
	}
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}

	resp, err := c.healthHTTP.Do(req)
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.Reachable = false
		res.Detail = err.Error()
		return res
	}
	defer resp.Body.Close()

	res.Reachable = true
	res.StatusCode = resp.StatusCode

	if resp.StatusCode == http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		var parsed struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &parsed) == nil && len(parsed.Data) > 0 {
			for _, m := range parsed.Data {
				if m.ID != "" {
					res.Models = append(res.Models, m.ID)
				}
			}
		}
		res.Detail = "OK"
	} else {
		res.Detail = fmt.Sprintf("Reachable (HTTP %d on /v1/models)", resp.StatusCode)
	}
	return res
}
