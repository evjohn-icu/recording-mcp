package generate

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// LoadPiChatConfig resolves one explicitly selected provider from a local Pi
// models.json file into an OpenAI-compatible ChatConfig. The configuration is
// trusted startup data, never HTTP request content: only the named provider
// entry is read, key commands ("!...") are never executed, environment key
// references are resolved, and remote plain-HTTP endpoints are rejected.
// No sessions, auth stores or user source databases are accessed.
func LoadPiChatConfig(path, provider, model string) (ChatConfig, error) {
	const prefix = "generate: pi "
	fail := func(reason string) (ChatConfig, error) {
		return ChatConfig{}, errors.New(prefix + reason)
	}
	if strings.TrimSpace(provider) == "" || strings.TrimSpace(model) == "" {
		return fail("provider and model are required")
	}
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fail("config location unavailable")
		}
		path = filepath.Join(home, ".pi", "agent", "models.json")
	}
	f, err := os.Open(path)
	if err != nil {
		return fail("models config unavailable")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return fail("invalid config size")
	}
	var config struct {
		Providers map[string]struct {
			API     string `json:"api"`
			BaseURL string `json:"baseUrl"`
			APIKey  string `json:"apiKey"`
			Models  []struct {
				ID  string `json:"id"`
				API string `json:"api"`
			} `json:"models"`
		} `json:"providers"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return fail("invalid models config")
	}
	selected, ok := config.Providers[provider]
	if !ok {
		return fail("selected provider not found")
	}
	api := selected.API
	found := false
	for _, m := range selected.Models {
		if m.ID == model {
			found = true
			if m.API != "" {
				api = m.API
			}
			break
		}
	}
	if !found {
		return fail("model not listed for selected provider")
	}
	// Responses-labelled gateways may also expose chat completions; explicit
	// selection opts into this compatibility path, not a Responses implementation.
	if api != "openai-completions" && api != "openai-responses" {
		return fail("unsupported API mode; chat-completions compatibility required")
	}
	key := strings.TrimSpace(selected.APIKey)
	if strings.HasPrefix(key, "!") {
		return fail("command-based keys are unsupported")
	}
	if value, exists := os.LookupEnv(key); exists {
		key = value
	} else if regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`).MatchString(key) {
		return fail("configured key environment variable is unset")
	}
	if key == "" {
		return fail("API key is empty")
	}
	u, err := url.Parse(selected.BaseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fail("invalid endpoint")
	}
	if u.Scheme == "http" {
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return fail("remote endpoint requires HTTPS")
		}
	}
	return ChatConfig{
		Endpoint: strings.TrimRight(selected.BaseURL, "/") + "/chat/completions",
		APIKey:   key,
		Model:    model,
	}, nil
}
