// TestSpeakerDiarizationEndToEndReal is the gated two-speaker acceptance run:
// real Whisper transcribes the synthetic fixture, the normal ingest path
// persists the turns, the real Community-1 diarization projects run-scoped
// anonymous speaker labels into the turn reads, and the review APIs bind an
// identity that a rerun never inherits. It needs the downloaded Whisper
// weights (.venv-whisper), the pinned Community-1 model files and a GPU.
//
//	SPEAKER_E2E=1 \
//	SPEAKER_E2E_SAMPLE=artifacts/whisper-2070-20261129/speaker/audio/two/two_speakers_16k.wav \
//	SPEAKER_E2E_AUDIO_CONFIG=/tmp/recording-whisper-integration/audio-analysis.json \
//	LOCAL_ASR_PYTHON=.venv-whisper/bin/python \
//	LOCAL_ASR_MODEL=Systran/faster-whisper-large-v3 \
//	go test ./internal/pipeline -run TestSpeakerDiarizationEndToEndReal -v
//
// The fixture is synthetic; no user recordings are read.
package pipeline_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/app"
	"recordingmcp/internal/asrprovider"
	"recordingmcp/internal/audioanalysis"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
)

func TestSpeakerDiarizationEndToEndReal(t *testing.T) {
	if os.Getenv("SPEAKER_E2E") != "1" {
		t.Skip("set SPEAKER_E2E=1 with SPEAKER_E2E_SAMPLE and SPEAKER_E2E_AUDIO_CONFIG to run the real two-speaker E2E")
	}
	sample := os.Getenv("SPEAKER_E2E_SAMPLE")
	if sample == "" {
		t.Skip("SPEAKER_E2E_SAMPLE is required")
	}
	configPath := os.Getenv("SPEAKER_E2E_AUDIO_CONFIG")
	if configPath == "" {
		t.Skip("SPEAKER_E2E_AUDIO_CONFIG is required")
	}
	ctx := context.Background()

	// 1. Decode the fixture into the managed 16 kHz mono s16le PCM form the
	// whole pipeline consumes.
	pcm, err := decodeWAVToPCM(t, sample)
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	sourceSHA := sha256HexBytes(readFileBytes(t, sample))

	dir := t.TempDir()
	store, err := memory.Open(filepath.Join(dir, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db := store.DB()
	audioDir := filepath.Join(dir, "audio")
	if err := os.MkdirAll(audioDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pcmPath := filepath.Join(audioDir, "e2e-speaker-recording.pcm")
	if err := os.WriteFile(pcmPath, pcm, 0o600); err != nil {
		t.Fatal(err)
	}
	durationMS, inputHash, err := audioanalysis.WholePCMInput(ctx, audioDir, filepath.Base(pcmPath))
	if err != nil {
		t.Fatal(err)
	}

	// 2. Real Whisper transcription through the shared transcriber selection.
	python := envOr("LOCAL_ASR_PYTHON", filepath.Join("..", "..", ".venv-whisper", "bin", "python"))
	transcriber, err := asrprovider.SelectTranscriber(asrprovider.TranscriberConfig{
		Provider: "local", LocalBackend: envOr("LOCAL_ASR_BACKEND", "whisper"),
		Python: python, Model: envOr("LOCAL_ASR_MODEL", "Systran/faster-whisper-large-v3"),
		Script: envOr("LOCAL_ASR_SCRIPT", filepath.Join("..", "..", "scripts", "local-asr.py")),
		Dtype:  "float16", Device: envOr("LOCAL_ASR_DEVICE", "cuda:0"),
		SegmentMS: 30000, OverlapMS: 2000,
	})
	if err != nil {
		t.Fatalf("select whisper transcriber: %v", err)
	}
	meta := asrprovider.MetaBasis{
		DeviceID: "e2e-speaker-device", RecordingID: "e2e-speaker-recording",
		ConversationID: "e2e-speaker-conv", Revision: "rev-1", SourceAudioSHA256: sourceSHA,
	}
	results, err := transcriber.Transcribe(ctx, pcmPath, meta)
	if err != nil {
		t.Fatalf("whisper transcribe: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("whisper returned no windows")
	}
	var report memory.IngestReport
	for i, result := range results {
		rep, err := store.IngestTranscript(ctx, result)
		if err != nil {
			t.Fatalf("ingest window %d: %v", i, err)
		}
		if i == 0 {
			report = rep
		}
	}
	recording := report.RecordingID

	// Whisper turns carry no speaker claim: before diarization every turn must
	// be label-free so the projection is the only speaker source.
	turnIDs := currentRecordingTurnIDs(t, store, recording)
	turnRows, _, err := store.GetCurrentTurns(ctx, turnIDs)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range turnRows {
		if row.SpeakerScopedID != nil {
			t.Fatalf("whisper turn %s carries ASR speaker label %q", row.ID, *row.SpeakerScopedID)
		}
	}
	readSnapshots := func() string {
		t.Helper()
		var encoded string
		if err := db.QueryRow(`SELECT json_group_array(json_array(id,result_json,content_sha256)) FROM
			(SELECT id,result_json,content_sha256 FROM source_attachments WHERE recording_id=? ORDER BY id)`, recording).Scan(&encoded); err != nil {
			t.Fatal(err)
		}
		var rawSpeakers string
		if err := db.QueryRow(`SELECT json_group_array(json_array(id,speaker_scoped_id,speaker_entity_id)) FROM
			(SELECT id,speaker_scoped_id,speaker_entity_id FROM turns WHERE recording_id=? ORDER BY id)`, recording).Scan(&rawSpeakers); err != nil {
			t.Fatal(err)
		}
		return encoded + "\n" + rawSpeakers
	}
	snapshotsBefore := readSnapshots()

	// 3. Real Community-1 diarization through the production runner.
	cfg, err := audioanalysis.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("load audio config: %v", err)
	}
	audio := audioanalysis.NewStore(db)
	enqueueDiarization := func(generation string) audioanalysis.EnqueueOutput {
		out, err := audio.Enqueue(ctx, audioanalysis.EnqueueInput{
			RecordingID: recording, Capability: audioanalysis.CapabilityDiarization,
			Generation: generation, Request: diarizationRequest(t, cfg, recording, sourceSHA, inputHash, durationMS, generation),
			MaxAttempts: 1,
		})
		if err != nil {
			t.Fatalf("enqueue diarization %s: %v", generation, err)
		}
		return out
	}
	runDiarization := func(generation string) string {
		t.Helper()
		out := enqueueDiarization(generation)
		resolved, err := cfg.Resolve(audioanalysis.CapabilityDiarization)
		if err != nil {
			t.Fatalf("resolve diarization: %v", err)
		}
		job, err := process.Claim(ctx, db, process.ClaimOptions{
			WorkerID: "e2e-speaker", Stages: []string{"audio_diarization"},
			Lease: 30 * time.Minute, ProcessorVersion: "e2e-speaker",
		})
		if err != nil {
			t.Fatalf("claim diarization job: %v", err)
		}
		if job.ID != out.JobID {
			t.Fatalf("claimed %s, want %s", job.ID, out.JobID)
		}
		runner := &audioanalysis.Runner{
			Store: audio,
			Analyzer: audioanalysis.SubprocessAnalyzer{
				Config: cfg, ConfigPath: configPath, Resolved: resolved,
			},
			Resolver:  e2ePCMResolver{pcmPath: pcmPath, sourceSHA: sourceSHA},
			AudioRoot: audioDir,
		}
		if err := runner.RunJob(ctx, *job); err != nil {
			t.Fatalf("diarization run %s: %v", generation, err)
		}
		status, err := audio.RunStatus(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if status != audioanalysis.StatusSucceeded {
			var errorCode string
			if err := db.QueryRow(`SELECT COALESCE(error_code,'') FROM audio_analysis_runs WHERE id=?`, out.RunID).Scan(&errorCode); err != nil {
				t.Fatal(err)
			}
			t.Fatalf("diarization run %s ended as %s (error_code=%s)", generation, status, errorCode)
		}
		return out.RunID
	}

	runID := runDiarization("e2e-gen-1")
	labelPattern := regexp.MustCompile(`^diar:` + regexp.QuoteMeta(runID) + `:SPEAKER_\d{2}$`)

	// 4. The app detail read carries run-scoped anonymous labels.
	svc := app.New(store, nil, nil, audioDir)
	turnPage := func() []app.TurnView {
		t.Helper()
		page, err := svc.TurnPage(ctx, report.ConversationID, recording, false, 0, 200)
		if err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	labels := map[string][]string{} // label -> evidence turn ids
	for _, turn := range turnPage() {
		if turn.SpeakerScopedID == nil || !strings.HasPrefix(*turn.SpeakerScopedID, "diar:") {
			continue
		}
		label := *turn.SpeakerScopedID
		if !labelPattern.MatchString(label) {
			t.Fatalf("turn %s label %q does not match the run-scoped form", turn.ID, label)
		}
		labels[label] = append(labels[label], turn.ID)
	}
	if len(labels) < 2 {
		current, err := audio.CurrentRuns(ctx, recording)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range current {
			t.Logf("diarization run=%s status=%s events=%d", run.RunID, run.Status, len(run.Events))
		}
		for _, turn := range turnPage() {
			t.Logf("unattributed turn=%s start=%v end=%v", turn.ID, turn.GlobalStartMS, turn.GlobalEndMS)
		}
		t.Fatalf("two-speaker fixture produced %d distinct diarization labels (%v), want >= 2; unknown turns are allowed but both voices must separate", len(labels), labels)
	}
	// The immutable transcript snapshots are untouched by the projection.
	var snapshotCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM source_attachments WHERE recording_id=? AND active=1`, recording).Scan(&snapshotCount); err != nil {
		t.Fatal(err)
	}
	if snapshotCount == 0 {
		t.Fatal("no active transcript attachment")
	}
	if readSnapshots() != snapshotsBefore {
		t.Fatal("diarization changed immutable transcript snapshot bytes or content hashes")
	}

	// 5. Review flow: propose and confirm one speaker with evidence from the
	// active revision; the identity resolves on the app read.
	firstLabel := sortedLabel(labels)
	rows, _, err := store.GetCurrentTurns(ctx, labels[firstLabel])
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("label %s lost its evidence turns", firstLabel)
	}
	revision := rows[0].TranscriptRevision
	proposal, err := svc.ProposeSpeakerBinding(ctx, recording, firstLabel, revision, []string{rows[0].ID}, "e2e-review")
	if err != nil {
		t.Fatalf("propose diarization binding: %v", err)
	}
	confirmed, err := svc.ConfirmSpeakerBinding(ctx, proposal.ID, "person:e2e-alice", "e2e-reviewer")
	if err != nil {
		t.Fatalf("confirm diarization binding: %v", err)
	}
	resolvedCount := 0
	for _, turn := range turnPage() {
		if turn.SpeakerScopedID != nil && *turn.SpeakerScopedID == firstLabel {
			if turn.SpeakerPersonID == nil || *turn.SpeakerPersonID != "person:e2e-alice" || !turn.SpeakerConfirmed {
				t.Fatalf("turn %s did not resolve the confirmed identity (%+v)", turn.ID, turn)
			}
			resolvedCount++
		}
	}
	if resolvedCount == 0 {
		t.Fatalf("label %s lost its turns after confirmation", firstLabel)
	}

	// 6. Rerun with a fresh generation: the old labels and the identity vanish
	// while the rerun is queued, confirming the superseded binding is
	// rejected, and the new run's labels never inherit the binding — the
	// reviewer must re-confirm.
	next := enqueueDiarization("e2e-gen-2")
	if next.RunID == runID {
		t.Fatal("rerun reused the run identity")
	}
	for _, turn := range turnPage() {
		if turn.SpeakerScopedID != nil && strings.HasPrefix(*turn.SpeakerScopedID, "diar:") {
			t.Fatalf("turn %s still shows %q while the rerun is queued", turn.ID, *turn.SpeakerScopedID)
		}
	}
	if _, err := svc.ConfirmSpeakerBinding(ctx, confirmed.ID, "person:e2e-alice", "e2e-reviewer"); err == nil {
		t.Fatal("confirming a superseded run's binding must be rejected")
	}
	runID2 := runDiarization("e2e-gen-2")
	if runID2 == runID {
		t.Fatal("the committed rerun reused the first run id")
	}
	pattern2 := regexp.MustCompile(`^diar:` + regexp.QuoteMeta(runID2) + `:SPEAKER_\d{2}$`)
	found2 := 0
	for _, turn := range turnPage() {
		if turn.SpeakerScopedID != nil && strings.HasPrefix(*turn.SpeakerScopedID, "diar:") {
			if !pattern2.MatchString(*turn.SpeakerScopedID) {
				t.Fatalf("turn %s carries stale label %q after the rerun committed", turn.ID, *turn.SpeakerScopedID)
			}
			if turn.SpeakerPersonID != nil {
				t.Fatalf("rerun inherited identity %v for turn %s", *turn.SpeakerPersonID, turn.ID)
			}
			found2++
		}
	}
	if found2 == 0 {
		t.Fatal("the rerun produced no labels; diarization must re-project deterministically on the same audio")
	}
}

// diarizationRequest builds the diarization request of the recording the same
// way the ingest side does.
func diarizationRequest(t *testing.T, cfg *audioanalysis.Config, recording, sourceSHA, inputHash string, durationMS int64, generation string) audioanalysis.Request {
	t.Helper()
	resolved, err := cfg.Resolve(audioanalysis.CapabilityDiarization)
	if err != nil {
		t.Fatalf("resolve diarization: %v", err)
	}
	files := map[string]string{}
	for _, file := range resolved.Files {
		files[file.Path] = file.SHA256
	}
	req := audioanalysis.Request{
		SchemaVersion: audioanalysis.ContractSchema, RecordingID: recording,
		SourceAudioSHA256: sourceSHA, InputSHA256: inputHash,
		ModelID: resolved.ModelID, ModelRevision: resolved.ModelRevision,
		ModelFilesSHA256: files, Capability: audioanalysis.CapabilityDiarization,
		StartMS: 0, EndMS: durationMS, ConfigSHA256: resolved.ConfigSHA256,
		SourceAttachmentIDs: []string{},
	}
	req.RunID = audioanalysis.ComputeRunID(req, generation)
	return req
}

// e2ePCMResolver serves the decoded fixture window to the analyzer.
type e2ePCMResolver struct {
	pcmPath   string
	sourceSHA string
}

func (r e2ePCMResolver) RecordingWindow(ctx context.Context, recordingID string, startMS, endMS int64) (io.ReadCloser, error) {
	file, err := os.Open(r.pcmPath)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(file, startMS*32, (endMS-startMS)*32), file}, nil
}

func (r e2ePCMResolver) SourceAudioSHA256(context.Context, string) (string, error) {
	return r.sourceSHA, nil
}

// decodeWAVToPCM extracts the 16 kHz mono s16le payload of a RIFF/WAVE fixture
// with ffmpeg, falling back to a direct RIFF parse when ffmpeg is absent.
func decodeWAVToPCM(t *testing.T, path string) ([]byte, error) {
	t.Helper()
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		out, err := exec.Command(ffmpeg, "-v", "error", "-i", path,
			"-f", "s16le", "-acodec", "pcm_s16le", "-ac", "1", "-ar", "16000", "-").Output()
		if err == nil && len(out) > 0 {
			return out, nil
		}
	}
	return parseWAVPCM(t, path)
}

// parseWAVPCM reads a canonical 16-bit mono PCM RIFF file without external
// tools and resamples nothing: the fixture is already 16 kHz mono.
func parseWAVPCM(t *testing.T, path string) ([]byte, error) {
	t.Helper()
	data := readFileBytes(t, path)
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, fmt.Errorf("%s is not a RIFF/WAVE file", path)
	}
	offset := 12
	for offset+8 <= len(data) {
		id := string(data[offset : offset+4])
		size := int64(data[offset+4]) | int64(data[offset+5])<<8 | int64(data[offset+6])<<16 | int64(data[offset+7])<<24
		body := offset + 8
		if id == "fmt " && body+16 <= len(data) {
			format := int(data[body]) | int(data[body+1])<<8
			channels := int(data[body+2]) | int(data[body+3])<<8
			rate := int(data[body+4]) | int(data[body+5])<<8 | int(data[body+6])<<16 | int(data[body+7])<<24
			if format != 1 || channels != 1 || rate != 16000 {
				return nil, fmt.Errorf("%s is %dch %dHz format %d; the fixture must be 16 kHz mono PCM", path, channels, rate, format)
			}
		}
		if id == "data" {
			end := body + int(size)
			if end > len(data) {
				end = len(data)
			}
			return data[body:end], nil
		}
		offset = body + int(size) + (int(size) & 1)
	}
	return nil, fmt.Errorf("%s carries no data chunk", path)
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

// currentRecordingTurnIDs lists the current turn ids of one recording.
func currentRecordingTurnIDs(t *testing.T, store *memory.Store, recording string) []string {
	t.Helper()
	rows, err := store.DB().Query(`SELECT id FROM turns WHERE recording_id=? AND `+memory.CurrentTurnPredicate("turns")+` ORDER BY global_start_ms`, recording)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// sortedLabel returns the lexicographically smallest label so the review flow
// is deterministic.
func sortedLabel(labels map[string][]string) string {
	best := ""
	for label := range labels {
		if best == "" || label < best {
			best = label
		}
	}
	return best
}
