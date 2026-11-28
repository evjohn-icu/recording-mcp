package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/consolidate"
)

func piConsolidateFixture(t *testing.T, providers string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(`{"providers":`+providers+`}`), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fixtureAPIKey(t *testing.T, path string) string {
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
	return cfg.Providers["p"].APIKey
}

func TestConsolidatePiProviderSelection(t *testing.T) {
	path := piConsolidateFixture(t, `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"saved-model"}]}}`)
	opts := consolidateOptions{
		piProvider:   "p",
		piModelsFile: path,
		model:        "saved-model",
		keyEnv:       "CONSOLIDATE_API_KEY", // default name, not an explicit flag
		timeout:      7 * time.Second,
	}
	gen, choice, err := buildConsolidateGeneratorFromFlags(opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if choice != "openai" {
		t.Fatalf("Pi selection should enable the real OpenAI-compatible generator, got %q", choice)
	}
	oc, ok := gen.(*consolidate.OpenAICompat)
	if !ok {
		t.Fatalf("unexpected generator type %T", gen)
	}
	if oc.Config.Model != "saved-model" || oc.Config.Endpoint != "https://model.example.test/v1/chat/completions" {
		t.Fatalf("unexpected resolved config: %+v", oc.Config)
	}
	if oc.Config.APIKey == "" || oc.Config.APIKey != fixtureAPIKey(t, path) {
		t.Fatal("resolved API key does not match the selected provider entry")
	}
}

func TestConsolidatePiProviderMissingInputs(t *testing.T) {
	path := piConsolidateFixture(t, `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`)
	for _, tc := range []struct{ provider, model string }{
		{"", "m"},
		{"missing", "m"},
		{"p", ""},
		{"p", "unlisted"},
	} {
		opts := consolidateOptions{piProvider: tc.provider, piModelsFile: path, model: tc.model}
		if _, _, err := buildConsolidateGeneratorFromFlags(opts, nil); err == nil {
			t.Errorf("provider=%q model=%q accepted", tc.provider, tc.model)
		}
	}
	// Unset environment-style key reference is rejected.
	path = piConsolidateFixture(t, `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1","apiKey":"SYNTHETIC_PI_KEY_ENV","models":[{"id":"m"}]}}`)
	opts := consolidateOptions{piProvider: "p", piModelsFile: path, model: "m"}
	if _, _, err := buildConsolidateGeneratorFromFlags(opts, nil); err == nil {
		t.Fatal("unset env key accepted")
	}
}

func TestConsolidatePiProviderRejectsUnsafeConfig(t *testing.T) {
	// Command-based keys must be rejected without execution or exposure.
	path := piConsolidateFixture(t, `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1","apiKey":"!touch should-never-execute","models":[{"id":"m"}]}}`)
	if _, _, err := buildConsolidateGeneratorFromFlags(consolidateOptions{piProvider: "p", piModelsFile: path, model: "m"}, nil); err == nil || strings.Contains(err.Error(), "touch") {
		t.Fatalf("command key executed or exposed: %v", err)
	}
	// Endpoint credentials in query/fragment and remote plain HTTP are unsafe.
	for _, providers := range []string{
		`{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1?key=private","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`,
		`{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1#token","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`,
		`{"p":{"api":"openai-completions","baseUrl":"http://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`,
	} {
		path := piConsolidateFixture(t, providers)
		if _, _, err := buildConsolidateGeneratorFromFlags(consolidateOptions{piProvider: "p", piModelsFile: path, model: "m"}, nil); err == nil {
			t.Fatalf("unsafe endpoint accepted: %s", providers)
		}
	}
}

func TestConsolidatePiProviderFlagConflicts(t *testing.T) {
	path := piConsolidateFixture(t, `{"p":{"api":"openai-completions","baseUrl":"https://model.example.test/v1","apiKey":"synthetic-secret","models":[{"id":"m"}]}}`)
	opts := consolidateOptions{piProvider: "p", piModelsFile: path, model: "m", url: "https://model.example.test/v1", keyEnv: "SOME_KEY", generator: "openai"}
	for _, name := range []string{"consolidate-url", "consolidate-key-env", "consolidate-generator"} {
		e := map[string]bool{name: true}
		if _, _, err := buildConsolidateGeneratorFromFlags(opts, e); err == nil {
			t.Fatalf("explicit --%s with Pi provider accepted", name)
		}
	}
}

func TestConsolidatePiModelsFileRequiresProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent-models.json")
	_, _, err := buildConsolidateGeneratorFromFlags(consolidateOptions{piModelsFile: path, model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "requires an explicit --consolidate-pi-provider") {
		t.Fatalf("expected provider validation before opening the absent file, got %v", err)
	}
}

func TestConsolidateLegacyEntrypointsUnchanged(t *testing.T) {
	// off/synthetic/openai keep their behavior when Pi is not selected.
	opts := consolidateOptions{generator: "off"}
	if gen, choice, err := buildConsolidateGeneratorFromFlags(opts, nil); err != nil || gen != nil || choice != "off" {
		t.Fatalf("off path changed: %v %v %v", gen, choice, err)
	}
	opts = consolidateOptions{generator: "synthetic"}
	gen, choice, err := buildConsolidateGeneratorFromFlags(opts, nil)
	if err != nil || choice != "synthetic" {
		t.Fatalf("synthetic path changed: %v", err)
	}
	if _, ok := gen.(consolidate.Synthetic); !ok {
		t.Fatalf("unexpected synthetic type %T", gen)
	}
	opts = consolidateOptions{generator: "openai", url: "http://127.0.0.1:9876", model: "m", keyEnv: "CONSOLIDATE_API_KEY", timeout: time.Second}
	t.Setenv("CONSOLIDATE_API_KEY", "")
	gen, choice, err = buildConsolidateGeneratorFromFlags(opts, nil)
	if err != nil || choice != "openai" {
		t.Fatalf("openai path changed: %v", err)
	}
	oc := gen.(*consolidate.OpenAICompat)
	if oc.Config.Endpoint != "http://127.0.0.1:9876" {
		t.Fatalf("unexpected endpoint %q", oc.Config.Endpoint)
	}
}

func TestConsolidatePiResolvedConfigJSON(t *testing.T) {
	// Guard the payload shape the handler sees: the model recorded on proposed
	// summaries must be the one the config uses.
	path := piConsolidateFixture(t, `{"p":{"api":"openai-responses","baseUrl":"http://localhost:9876/v1","apiKey":"synthetic-secret","models":[{"id":"saved-model"}]}}`)
	t.Setenv("SYNTHETIC_PI_KEY_ENV", "")
	gen, _, err := buildConsolidateGeneratorFromFlags(consolidateOptions{
		piProvider: "p", piModelsFile: path, model: "saved-model",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	oc := gen.(*consolidate.OpenAICompat)
	raw, err := json.Marshal(map[string]string{"model": oc.Config.Model, "endpoint": oc.Config.Endpoint})
	if err != nil {
		t.Fatal(err)
	}
	var resolved map[string]string
	if err := json.Unmarshal(raw, &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved["model"] != "saved-model" || resolved["endpoint"] != "http://localhost:9876/v1/chat/completions" {
		t.Fatalf("unexpected resolved payload: %v", resolved)
	}
}
