package generate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

type ChatConfig struct {
	Endpoint, APIKey, Model string
	Temperature             *float64
	HTTPClient              *http.Client
}

type responseMetadata struct {
	status    int
	bytesRead int
	requestID string
}

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// A cause remains available to errors.Is/As, but never supplies the text
// copied into a worker log or persisted attempt.
type responseError struct {
	responseMetadata
	kind  string
	cause error
}

func (e *responseError) Error() string {
	message := "generate: " + e.kind
	if e.status != 0 {
		message += fmt.Sprintf(" status=%d bytes=%d", e.status, e.bytesRead)
	}
	if requestIDPattern.MatchString(e.requestID) {
		message += " request_id=" + e.requestID
	}
	return message
}

func (e *responseError) Unwrap() error { return e.cause }

func (m responseMetadata) failure(kind string, cause error) error {
	return &responseError{responseMetadata: m, kind: kind, cause: cause}
}

func ChatCompletion(ctx context.Context, cfg ChatConfig, system, user string) (string, error) {
	var meta responseMetadata
	return meta.chatCompletion(ctx, cfg, system, user)
}

func (meta *responseMetadata) chatCompletion(ctx context.Context, cfg ChatConfig, system, user string) (string, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return "", errors.New("generate: empty endpoint")
	}
	body, err := json.Marshal(chatRequest{
		Model: cfg.Model,
		Messages: []chatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		Temperature: cfg.Temperature,
	})
	if err != nil {
		return "", fmt.Errorf("generate: encode request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", meta.failure("build_request", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(cfg.APIKey) != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return "", meta.failure("request", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	*meta = responseMetadata{status: resp.StatusCode, bytesRead: len(data), requestID: resp.Header.Get("X-Request-ID")}
	if err != nil {
		return "", meta.failure("read_response", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", meta.failure("http_status", nil)
	}

	var out chatResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return "", meta.failure("decode_response", err)
	}
	if out.Error != nil {
		return "", meta.failure("provider_error", nil)
	}
	if len(out.Choices) == 0 {
		return "", meta.failure("empty_choices", nil)
	}
	content := stripJSONFence(out.Choices[0].Message.Content)
	if strings.TrimSpace(content) == "" {
		return "", meta.failure("empty_content", nil)
	}

	return content, nil
}
