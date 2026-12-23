package irodori

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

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

	resp, err := c.synthHTTP.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("request irodori-cpu (%s): %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("irodori-cpu returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	audio, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read audio response: %w", err)
	}
	if len(audio) == 0 {
		return nil, fmt.Errorf("irodori-cpu returned empty audio body")
	}
	return audio, nil
}

// CheckHealth probes irodori-cpu for connectivity and optionally extracts available models.
func (c *Client) CheckHealth(ctx context.Context, baseURL string) HealthResult {
	start := time.Now()
	endpoint := modelsEndpoint(baseURL)
	res := HealthResult{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		res.Detail = fmt.Sprintf("invalid url: %v", err)
		res.LatencyMs = time.Since(start).Milliseconds()
		return res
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
