package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"recordingmcp/internal/consolidate"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
	"testing"
	"time"
)

func TestValidateRealMode(t *testing.T) {
	cases := []struct {
		name           string
		executor       string
		generator      string
		allowSynthetic bool
		wantErr        string
	}{
		{
			name:      "pipeline with synthetic generator is rejected without the flag",
			executor:  "pipeline",
			generator: "synthetic",
			wantErr:   "--generator synthetic produces placeholder candidates; pass --allow-synthetic for demos and tests only",
		},
		{
			name:           "pipeline with synthetic generator is allowed with the flag",
			executor:       "pipeline",
			generator:      "synthetic",
			allowSynthetic: true,
		},
		{
			name:      "pipeline with off generator needs no flag",
			executor:  "pipeline",
			generator: "off",
		},
		{
			name:      "pipeline with openai generator needs no flag",
			executor:  "pipeline",
			generator: "openai",
		},
		{
			name:      "synthetic executor stays demo-only but permitted",
			executor:  "synthetic",
			generator: "synthetic",
		},
		{
			name:      "other executor and generator names do not trip the guard",
			executor:  "pipeline",
			generator: "unknown-name",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateRealMode(tc.executor, tc.generator, "off", tc.allowSynthetic)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateRealMode(%q, %q, %v) = %v, want nil", tc.executor, tc.generator, tc.allowSynthetic, err)
				}
				return
			}
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("validateRealMode(%q, %q, %v) = %v, want %q", tc.executor, tc.generator, tc.allowSynthetic, err, tc.wantErr)
			}
		})
	}
}

func TestValidateRealModeConsolidateSynthetic(t *testing.T) {
	err := validateRealMode("pipeline", "off", "synthetic", false)
	if err == nil || err.Error() != "--consolidate-generator synthetic produces placeholder consolidation summaries; pass --allow-synthetic for demos and tests only" {
		t.Fatalf("consolidate synthetic guard = %v", err)
	}
	if err := validateRealMode("pipeline", "off", "synthetic", true); err != nil {
		t.Fatalf("consolidate synthetic with flag = %v", err)
	}
	if err := validateRealMode("pipeline", "off", "openai", false); err != nil {
		t.Fatalf("openai consolidation needs no flag: %v", err)
	}
}

func TestBuildConsolidateGeneratorSelection(t *testing.T) {
	t.Setenv("CONSOLIDATE_API_KEY", "secret-key")
	gen, err := buildConsolidateGenerator("off", "http://localhost", "m", "CONSOLIDATE_API_KEY", time.Second)
	if err != nil || gen != nil {
		t.Fatalf("off generator = %v, %v", gen, err)
	}
	gen, err = buildConsolidateGenerator("", "", "", "", 0)
	if err != nil || gen != nil {
		t.Fatalf("empty generator name = %v, %v", gen, err)
	}
	if _, err = buildConsolidateGenerator("synthetic", "", "", "", 0); err != nil {
		t.Fatalf("synthetic generator: %v", err)
	}
	if _, err = buildConsolidateGenerator("openai", "", "m", "", 0); err == nil || err.Error() != "--consolidate-url is required for the openai consolidation generator" {
		t.Fatalf("missing endpoint error = %v", err)
	}
	if _, err = buildConsolidateGenerator("turbo", "", "", "", 0); err == nil {
		t.Fatal("unknown consolidation generator accepted")
	}
	openai, err := buildConsolidateGenerator("openai", "http://localhost:8080", "consolidate-m", "CONSOLIDATE_API_KEY", 7*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cfg, ok := openai.(*consolidate.OpenAICompat)
	if !ok {
		t.Fatalf("openai selection built %T", openai)
	}
	if cfg.Config.Endpoint != "http://localhost:8080" || cfg.Config.Model != "consolidate-m" || cfg.Config.APIKey != "secret-key" || cfg.Config.HTTPClient.Timeout != 7*time.Second {
		t.Fatalf("openai config = %+v", cfg.Config)
	}
}

// TestConsolidateAutoScanGatedOnGenerator pins the off-path: a worker without
// a configured consolidation generator never runs the auto sweep, so off can
// never enqueue auto-maintained consolidations; the sweep also requires the
// stage to be registered on the claim set.
func TestConsolidateAutoScanGatedOnGenerator(t *testing.T) {
	if consolidateAutoScanEnabled(nil, []string{"extract", "consolidate"}) {
		t.Fatal("off generator must never run the auto scan")
	}
	if consolidateAutoScanEnabled(consolidate.Synthetic{}, []string{"extract"}) {
		t.Fatal("stageless worker must never run the auto scan")
	}
	if !consolidateAutoScanEnabled(consolidate.Synthetic{}, []string{"extract", "consolidate"}) {
		t.Fatal("configured generator with the stage must run the auto scan")
	}
}

type recordingExecutor struct{ got string }

func (e *recordingExecutor) Execute(_ context.Context, j process.Job) (string, error) {
	e.got = j.Stage
	return j.Stage, nil
}

func TestWorldlineStageRouterUsesScopedWorldlineExecutor(t *testing.T) {
	next := &recordingExecutor{}
	world := &recordingExecutor{}
	r := routeWorldlineJobs(next, world)
	if _, err := r.Execute(context.Background(), process.Job{Stage: "worldline"}); err != nil {
		t.Fatal(err)
	}
	if world.got != "worldline" || next.got != "" {
		t.Fatalf("worldline route=%q base=%q", world.got, next.got)
	}
	if _, err := r.Execute(context.Background(), process.Job{Stage: "embed"}); err != nil {
		t.Fatal(err)
	}
	if next.got != "embed" {
		t.Fatalf("base executor did not receive embed stage: %q", next.got)
	}
}

func TestLegacyWorkerDefaultDoesNotEnableWorldlineWithoutPlane(t *testing.T) {
	if containsStage(workerStages("extract,publish,curate,embed", false, false), "worldline") {
		t.Fatal("legacy worker default unexpectedly requires an event-plane path")
	}
	if !containsStage(workerStages("extract,publish,curate,embed", true, false), "worldline") {
		t.Fatal("profile worker default omitted worldline")
	}
	if containsStage(workerStages("extract,publish,curate,embed", true, true), "worldline") {
		t.Fatal("explicit stage selection was unexpectedly changed")
	}
}

func TestWorldlineExecutorUsesConfiguredScopeAndPlane(t *testing.T) {
	store, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	events := filepath.Join(t.TempDir(), "events.db")
	executor := &WorldlineJobExecutor{Store: store, Scope: "local", EventsPath: events}
	payload, _ := json.Marshal(map[string]string{"scope": "other-profile", "request_id": "worker-test-2"})
	job := process.Job{Stage: "worldline", PayloadJSON: string(payload)}
	if _, err := executor.Execute(context.Background(), job); err == nil {
		t.Fatal("payload-selected profile was accepted")
	}
}
