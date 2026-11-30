package web

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"recordingmcp/internal/app"
	"recordingmcp/internal/cloudsync"
	"recordingmcp/internal/ingest"
	"recordingmcp/internal/process"
)

func TestCapabilitiesRequiresSessionAndReportsWorkerState(t *testing.T) {
	env := newTestEnv(t, "")
	resp := env.raw(t, http.MethodGet, "/api/capabilities", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated capabilities: %d", resp.StatusCode)
	}

	// Without a configured ASR provider the answer explains why uploads would
	// be rejected instead of pretending they are available.
	status, data := env.do(t, http.MethodGet, "/api/capabilities", "", nil)
	if status != http.StatusOK {
		t.Fatalf("capabilities: %d %s", status, data)
	}
	var caps app.Capabilities
	if err := json.Unmarshal(data, &caps); err != nil {
		t.Fatal(err)
	}
	if caps.ASR.Configured || caps.ASR.Available || caps.ASR.Reason != "asr_not_configured" {
		t.Fatalf("unconfigured ASR: %+v", caps.ASR)
	}
	if caps.Retrieval.DefaultVersion != "v1" || caps.Limits.UploadBytes != app.MaxUploadBytes {
		t.Fatalf("defaults: %+v", caps)
	}

	// With a matching live worker the capability flips to available.
	env.server.svc.ASRProvider = "fixture"
	if err := process.WriteHeartbeat(context.Background(), env.store.DB(), process.Heartbeat{
		WorkerID: "w-asr", PID: 1, Stages: []string{"asr"}, ASRProvider: "fixture", ASRAvailable: true, EmbedProvider: "hash",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	status, data = env.do(t, http.MethodGet, "/api/capabilities", "", nil)
	if status != http.StatusOK {
		t.Fatalf("capabilities: %d %s", status, data)
	}
	caps = app.Capabilities{}
	if err := json.Unmarshal(data, &caps); err != nil {
		t.Fatal(err)
	}
	if !caps.ASR.Available || !caps.Worker.Alive || caps.Worker.Count != 1 || caps.ASR.Reason != "" {
		t.Fatalf("available ASR: %+v worker=%+v", caps.ASR, caps.Worker)
	}
}

func TestCapabilitiesImportReadiness(t *testing.T) {
	for _, tc := range []struct {
		name, provider    string
		importer, decoder bool
		reason            string
	}{
		{"disabled", "off", false, false, "import_disabled"},
		{"off", "off", true, true, "asr_unavailable"},
		{"decoder_missing", "fixture", true, false, "decoder_unavailable"},
		{"queue_without_worker", "fixture", true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, "")
			env.server.svc.ASRProvider = tc.provider
			if tc.importer {
				cfg := ingest.Config{Store: env.store, DB: env.store.DB(), AudioDir: env.audioDir, ASRProvider: tc.provider, Transcription: cloudsync.FixtureTranscriber{}}
				if tc.decoder {
					cfg.Decoder = &fakeAudioDecoder{}
				}
				importer, err := ingest.New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				env.server.importer = importer
			}
			status, data := env.do(t, http.MethodGet, "/api/capabilities", "", nil)
			var body struct {
				Import *struct {
					Available bool   `json:"available"`
					Reason    string `json:"reason"`
					Action    string `json:"action"`
				} `json:"import"`
			}
			if status != 200 || json.Unmarshal(data, &body) != nil || body.Import == nil {
				t.Fatalf("missing readiness: %d %s", status, data)
			}
			if body.Import.Available != (tc.reason == "") || body.Import.Reason != tc.reason {
				t.Fatalf("readiness: %s", data)
			}
			if tc.reason != "" && body.Import.Action == "" {
				t.Fatalf("missing action: %s", data)
			}
			if tc.reason == "" && (body.Import.Reason != "" || body.Import.Action != "") {
				t.Fatalf("ready has reason: %s", data)
			}
		})
	}
}
