package generate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGeneratorResponseErrorCopies(t *testing.T) {
	const canary = "PRIVATE-RECORDING-CANARY"
	const requestID = "req_123-abc"
	cases := []struct {
		kind   string
		status int
		body   string
	}{
		{"http_status", 429, canary},
		{"provider_error", 200, `{"error":{"message":"` + canary + `","type":"` + canary + `","code":"` + canary + `"}}`},
		{"empty_choices", 200, `{"choices":[],"debug":"` + canary + `"}`},
		{"empty_content", 200, `{"choices":[{}],"debug":"` + canary + `"}`},
		{"decode_response", 200, canary},
		{"decode_candidates", 200, chatReply(`{"candidates":["` + canary + `"]}`)},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Request-ID", requestID)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			gen := &OpenAICompat{Endpoint: srv.URL}
			_, _, err := gen.Generate(t.Context(), canary, nil)
			if err == nil {
				t.Fatal("expected generation failure")
			}
			// Worker log and attempt copies both render the returned error.
			for _, text := range []string{err.Error(), fmt.Sprintf("execute: %+v", err)} {
				if strings.Contains(text, canary) {
					t.Fatal("response leaked into error copy")
				}
				for _, field := range []string{tc.kind, fmt.Sprintf("status=%d", tc.status), fmt.Sprintf("bytes=%d", len(tc.body)), "request_id=" + requestID} {
					if !strings.Contains(text, field) {
						t.Errorf("missing %q in %q", field, text)
					}
				}
			}
			var syntax *json.SyntaxError
			var badType *json.UnmarshalTypeError
			if tc.kind == "decode_response" && !errors.As(err, &syntax) || tc.kind == "decode_candidates" && !errors.As(err, &badType) {
				t.Fatal("lost JSON error classification")
			}
		})
	}
}

func TestChatCompletionRejectsUnusableRequestID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Request-ID", "secret words from recording")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	_, err := ChatCompletion(t.Context(), ChatConfig{Endpoint: srv.URL}, "", "")
	if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "request_id=") {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = ChatCompletion(ctx, ChatConfig{Endpoint: srv.URL}, "", "")
	if !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation classification")
	}
}
