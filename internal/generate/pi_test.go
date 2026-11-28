package generate

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func piFixture(t *testing.T, providers string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models.json")
	raw := `{"providers":` + providers + `}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fixtureKey(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Providers map[string]struct {
			APIKey string `json:"apiKey"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.Providers["fixture"].APIKey
}

func TestLoadPiChatConfigSelectedProvider(t *testing.T) {
	path := piFixture(t, `{"fixture":{"api":"openai-responses","baseUrl":"https://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"synthetic"}]}}`)
	cfg, err := LoadPiChatConfig(path, "fixture", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint != "https://model.example.test/v1/chat/completions" || cfg.Model != "synthetic" {
		t.Fatalf("wrong resolved configuration: %+v", cfg)
	}
	if cfg.APIKey != fixtureKey(t, path) {
		t.Fatalf("resolved API key does not match the selected provider entry")
	}
	if cfg.Temperature != nil || cfg.HTTPClient != nil {
		t.Fatalf("unexpected transport defaults: %+v", cfg)
	}
}

func TestLoadPiChatConfigModelAPIOverridesProvider(t *testing.T) {
	// A model entry may override the provider API; chat-completions
	// compatibility still applies to the override.
	path := piFixture(t, `{"p":{"api":"anthropic-messages","baseUrl":"https://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"m","api":"openai-completions"}]}}`)
	if _, err := LoadPiChatConfig(path, "p", "m"); err != nil {
		t.Fatal(err)
	}
}

func TestLoadPiChatConfigEnvKeyReference(t *testing.T) {
	path := piFixture(t, `{"p":{"api":"openai-completions","baseUrl":"http://localhost:9876/v1","apiKey":"SYNTHETIC_PI_KEY_ENV","models":[{"id":"m"}]}}`)
	t.Setenv("SYNTHETIC_PI_KEY_ENV", "resolved-secret")
	cfg, err := LoadPiChatConfig(path, "p", "m")
	if err != nil || cfg.APIKey != "resolved-secret" {
		t.Fatalf("env reference unresolved: %+v, %v", cfg, err)
	}
}

func TestLoadPiChatConfigMissingInputs(t *testing.T) {
	path := piFixture(t, `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`)
	for _, tc := range []struct{ provider, model string }{
		{"", "m"},
		{"  ", "m"},
		{"p", ""},
		{"p", "  "},
		{"missing", "m"},
		{"p", "unlisted"},
	} {
		if _, err := LoadPiChatConfig(path, tc.provider, tc.model); err == nil {
			t.Errorf("provider=%q model=%q accepted", tc.provider, tc.model)
		}
	}
	// Unset environment-style key reference must be rejected, not sent empty.
	path = piFixture(t, `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1","apiKey":"SYNTHETIC_PI_KEY_ENV","models":[{"id":"m"}]}}`)
	if _, err := LoadPiChatConfig(path, "p", "m"); err == nil || !strings.Contains(err.Error(), "unset") {
		t.Fatalf("unset env key accepted: %v", err)
	}
	if _, err := LoadPiChatConfig(filepath.Join(t.TempDir(), "absent.json"), "p", "m"); err == nil {
		t.Fatal("missing config file accepted")
	}
}

func TestLoadPiChatConfigRejectsCommandKey(t *testing.T) {
	// "!touch should-never-execute" must be rejected without running and the
	// key value must not appear in the error message.
	path := piFixture(t, `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1","apiKey":"!touch should-never-execute","models":[{"id":"m"}]}}`)
	_, err := LoadPiChatConfig(path, "p", "m")
	if err == nil || strings.Contains(err.Error(), "touch") || strings.Contains(err.Error(), "should-never-execute") {
		t.Fatalf("command key executed or exposed: %v", err)
	}
}

func TestLoadPiChatConfigRejectsUnsafeEndpointsAndKeys(t *testing.T) {
	for _, tc := range []struct {
		name, providers string
	}{
		{"query credentials", `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1?key=private","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`},
		{"fragment", `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1#token","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`},
		{"userinfo", `{"p":{"api":"openai-completions","baseUrl":"https://user:pass@model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`},
		{"remote plain http", `{"p":{"api":"openai-completions","baseUrl":"http://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`},
		{"file scheme", `{"p":{"api":"openai-completions","baseUrl":"file:///etc/models","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`},
		{"missing host", `{"p":{"api":"openai-completions","baseUrl":"https:///v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`},
		{"unsupported api", `{"p":{"api":"anthropic-messages","baseUrl":"https://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`},
	} {
		path := piFixture(t, tc.providers)
		if _, err := LoadPiChatConfig(path, "p", "m"); err == nil {
			t.Errorf("%s accepted", tc.name)
		} else if strings.Contains(err.Error(), "synthetic-secret") || strings.Contains(err.Error(), "pass") {
			t.Errorf("%s leaked secrets: %v", tc.name, err)
		}
	}
	// Loopback plain HTTP stays allowed for local test endpoints.
	path := piFixture(t, `{"p":{"api":"openai-completions","baseUrl":"http://127.0.0.1:9876/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`)
	if _, err := LoadPiChatConfig(path, "p", "m"); err != nil {
		t.Fatalf("loopback http rejected: %v", err)
	}
}

func TestLoadPiChatConfigRejectsInvalidConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(`{"bad":"synthetic-secret"`), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := LoadPiChatConfig(path, "p", "m")
	if err == nil || strings.Contains(err.Error(), "synthetic-secret") {
		t.Fatalf("invalid config exposed secrets: %v", err)
	}
}

func TestLoadPiChatConfigUsableForChatCompletion(t *testing.T) {
	// The resolved config must be directly usable by ChatCompletion against a
	// local test endpoint.
	endpointSeen := ""
	authSeen := ""
	modelSeen := ""
	srv := &http.Server{
		Addr: "127.0.0.1:0",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			endpointSeen = r.URL.Path
			authSeen = r.Header.Get("Authorization")
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			modelSeen = body.Model
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		}),
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()

	path := piFixture(t, `{"p":{"api":"openai-completions","baseUrl":"http://`+ln.Addr().String()+`/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`)
	cfg, err := LoadPiChatConfig(path, "p", "m")
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	out, err := ChatCompletion(t.Context(), cfg, "sys", "user")
	if err != nil {
		t.Fatal(err)
	}
	if out != "ok" || endpointSeen != "/v1/chat/completions" || modelSeen != "m" || authSeen != "Bearer synthetic-secret" {
		t.Fatalf("unexpected request: path=%s model=%s auth=%q out=%q", endpointSeen, modelSeen, authSeen, out)
	}
}
