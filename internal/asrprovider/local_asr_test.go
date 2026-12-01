package asrprovider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/asrinput"
)

func writeStub(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stub.py")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func writePCM(t *testing.T, durationMS int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audio.pcm")
	if err := os.WriteFile(path, make([]byte, durationMS*32), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func localTestMeta() MetaBasis {
	return MetaBasis{
		DeviceID: "device:test", RecordingID: "recording:test", ConversationID: "conversation:test",
		Revision: "asr-v1", SourceAudioSHA256: "sha256:abc",
	}
}

func requirePython(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
}

func TestLocalTranscriberMapsWindows(t *testing.T) {
	requirePython(t)
	script := writeStub(t, `import json, os, sys
args = sys.argv[1:]
pcm = args[args.index("--pcm") + 1]
duration = os.path.getsize(pcm) // 32
print(json.dumps({"language": "Chinese", "windows": [
    {"index": 1, "start_ms": 0, "end_ms": 30000, "text": "  first window  "},
    {"index": 2, "start_ms": 28000, "end_ms": duration, "text": "second window"},
]}))
`)
	tr := LocalTranscriber{
		Python: "python3", Script: script, Backend: "ark", Model: "Edge0/ARK-ASR-0.6B",
		Dtype: "float16", Device: "cuda:0", SegmentMS: 30000, OverlapMS: 2000, MaxNewTokens: 512,
	}
	results, err := tr.Transcribe(context.Background(), writePCM(t, 31000), localTestMeta())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("want 2 windows, got %d", len(results))
	}
	first := results[0]
	if first.Source.Provider != "local-ark" {
		t.Fatalf("provider = %q, want local-ark", first.Source.Provider)
	}
	if first.Source.Model == nil || *first.Source.Model != "Edge0/ARK-ASR-0.6B" {
		t.Fatalf("model = %v, want Edge0/ARK-ASR-0.6B", first.Source.Model)
	}
	if first.Source.SegmentOffsetMS != 0 || first.Source.SegmentDurationMS != 30000 {
		t.Fatalf("segment = %d+%d, want 0+30000", first.Source.SegmentOffsetMS, first.Source.SegmentDurationMS)
	}
	if got := first.Turns[0].Text; got != "first window" {
		t.Fatalf("text = %q, want trimmed text", got)
	}
	if first.Turns[0].Confidence != nil {
		t.Fatal("local ASR must not fabricate confidence")
	}
	second := results[1]
	if second.Source.SegmentOffsetMS != 28000 || second.Source.SegmentDurationMS != 3000 {
		t.Fatalf("second segment = %d+%d, want 28000+3000", second.Source.SegmentOffsetMS, second.Source.SegmentDurationMS)
	}
}

func TestLocalTranscriberPassesFloat16Flags(t *testing.T) {
	requirePython(t)
	script := writeStub(t, `import json, sys
args = sys.argv[1:]
print(json.dumps({"windows": [{"index": 1, "start_ms": 0, "end_ms": 1000,
    "text": " ".join(args)}]}))
`)
	tr := LocalTranscriber{
		Python: "python3", Script: script, Backend: "qwen", Model: "Qwen/Qwen3-ASR-1.7B",
		Dtype: "float16", Device: "cuda:0", Language: "Chinese", Revision: "abc123",
		SegmentMS: 30000, OverlapMS: 2000, MaxNewTokens: 512,
	}
	results, err := tr.Transcribe(context.Background(), writePCM(t, 1000), localTestMeta())
	if err != nil {
		t.Fatal(err)
	}
	text := results[0].Turns[0].Text
	for _, want := range []string{"--backend qwen", "--model Qwen/Qwen3-ASR-1.7B", "--dtype float16", "--device cuda:0", "--language Chinese", "--revision abc123", "--window-ms 30000", "--overlap-ms 2000"} {
		if !strings.Contains(text, want) {
			t.Fatalf("runner args missing %q: %s", want, text)
		}
	}
}

func TestLocalTranscriberDoesNotLeakEnvironment(t *testing.T) {
	requirePython(t)
	t.Setenv("LOCAL_ASR_SECRET", "should-not-reach-runner")
	script := writeStub(t, `import json, os, sys
print(json.dumps({"windows": [{"index": 1, "start_ms": 0, "end_ms": 1000,
    "text": "secret=" + os.environ.get("LOCAL_ASR_SECRET", "absent") + " path=" + str(bool(os.environ.get("PATH")))}]}))
`)
	tr := LocalTranscriber{Python: "python3", Script: script, Backend: "ark", Model: "m", Dtype: "float16"}
	results, err := tr.Transcribe(context.Background(), writePCM(t, 1000), localTestMeta())
	if err != nil {
		t.Fatal(err)
	}
	if text := results[0].Turns[0].Text; text != "secret=absent path=True" {
		t.Fatalf("runner environment = %q, want secrets filtered and PATH kept", text)
	}
}

func TestLocalTranscriberTimeout(t *testing.T) {
	requirePython(t)
	script := writeStub(t, "import time\ntime.sleep(5)\n")
	tr := LocalTranscriber{Python: "python3", Script: script, Backend: "ark", Model: "m", Dtype: "float16", Timeout: 100 * time.Millisecond}
	_, err := tr.Transcribe(context.Background(), writePCM(t, 1000), localTestMeta())
	if err == nil || !strings.Contains(err.Error(), "local ASR runner failed") {
		t.Fatalf("error = %v, want timeout failure", err)
	}
}

func TestLocalTranscriberRejectsRunnerFailure(t *testing.T) {
	requirePython(t)
	script := writeStub(t, "import sys\nprint('model weights missing', file=sys.stderr)\nsys.exit(4)\n")
	tr := LocalTranscriber{Python: "python3", Script: script, Backend: "ark", Model: "m", Dtype: "float16"}
	_, err := tr.Transcribe(context.Background(), writePCM(t, 1000), localTestMeta())
	if err == nil || !strings.Contains(err.Error(), "model weights missing") {
		t.Fatalf("error = %v, want stderr detail", err)
	}
}

func TestLocalTranscriberRejectsInvalidOutput(t *testing.T) {
	requirePython(t)
	tr := LocalTranscriber{Python: "python3", Script: writeStub(t, "print('not json')\n"), Backend: "ark", Model: "m", Dtype: "float16"}
	if _, err := tr.Transcribe(context.Background(), writePCM(t, 1000), localTestMeta()); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("error = %v, want invalid JSON", err)
	}
	tr.Script = writeStub(t, `import json
print(json.dumps({"windows": [{"index": 1, "start_ms": 0, "end_ms": 99999, "text": "x"}]}))
`)
	if _, err := tr.Transcribe(context.Background(), writePCM(t, 1000), localTestMeta()); err == nil || !strings.Contains(err.Error(), "invalid bounds") {
		t.Fatalf("error = %v, want invalid bounds", err)
	}
}

func TestPlanWindowsMatchesRunnerDryRun(t *testing.T) {
	requirePython(t)
	script := filepath.Join("..", "..", "scripts", "local-asr.py")
	pcm := writePCM(t, 31000)
	out, err := exec.Command("python3", script, "--backend", "ark", "--model", "unused",
		"--pcm", pcm, "--dry-run", "--window-ms", "30000", "--overlap-ms", "2000").Output()
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	var doc struct {
		Windows []struct {
			StartMS int64 `json:"start_ms"`
			EndMS   int64 `json:"end_ms"`
		} `json:"windows"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("dry-run output: %v", err)
	}
	plan, err := PlanWindows(31000, 30000, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != len(doc.Windows) {
		t.Fatalf("plan windows = %d, runner windows = %d", len(plan), len(doc.Windows))
	}
	for i, window := range plan {
		if window.StartMS != doc.Windows[i].StartMS || window.EndMS != doc.Windows[i].EndMS {
			t.Fatalf("window %d = %d-%d, runner = %d-%d: planning drift breaks --skip",
				i+1, window.StartMS, window.EndMS, doc.Windows[i].StartMS, doc.Windows[i].EndMS)
		}
	}
}

func TestLocalASREnvExcludesSecrets(t *testing.T) {
	requirePython(t)
	for _, key := range []string{"VOLC_API_KEY", "EMBED_API_KEY", "GENERATOR_API_KEY", "MEMORY_PROFILE_PASSWORD"} {
		t.Setenv(key, "secret-"+key)
	}
	t.Setenv("CUDA_VISIBLE_DEVICES", "0")
	t.Setenv("HF_HOME", "/tmp/hf-home")
	script := writeStub(t, `import json, os, sys
keys = ["VOLC_API_KEY", "EMBED_API_KEY", "GENERATOR_API_KEY", "MEMORY_PROFILE_PASSWORD",
        "PATH", "HOME", "CUDA_VISIBLE_DEVICES", "HF_HOME"]
print(json.dumps({"windows": [{"index": 1, "start_ms": 0, "end_ms": 1000,
    "text": " ".join(k + "=" + ("yes" if os.environ.get(k) else "no") for k in keys)}]}))
`)
	tr := LocalTranscriber{Python: "python3", Script: script, Backend: "ark", Model: "m", Dtype: "float16"}
	results, err := tr.Transcribe(context.Background(), writePCM(t, 1000), localTestMeta())
	if err != nil {
		t.Fatal(err)
	}
	text := results[0].Turns[0].Text
	for _, banned := range []string{"VOLC_API_KEY=yes", "EMBED_API_KEY=yes", "GENERATOR_API_KEY=yes", "MEMORY_PROFILE_PASSWORD=yes"} {
		if strings.Contains(text, banned) {
			t.Fatalf("runner inherited a secret: %s", text)
		}
	}
	for _, kept := range []string{"PATH=yes", "HOME=yes", "CUDA_VISIBLE_DEVICES=yes", "HF_HOME=yes"} {
		if !strings.Contains(text, kept) {
			t.Fatalf("runner lost %s: %s", kept, text)
		}
	}
}

func TestLocalTranscriberStreamsCommittedWindows(t *testing.T) {
	requirePython(t)
	argsLog := filepath.Join(t.TempDir(), "args.txt")
	script := writeStub(t, `import json, os, sys
args = sys.argv[1:]
pcm = args[args.index("--pcm") + 1]
duration = os.path.getsize(pcm) // 32
skip = set()
if "--skip" in args:
    skip = {int(x) for x in args[args.index("--skip") + 1].split(",") if x}
open(os.environ["STREAM_ARGS"], "w").write(" ".join(args))
for i, (s, e) in enumerate([(0, 30000), (28000, duration)], 1):
    if i in skip:
        continue
    print(json.dumps({"index": i, "start_ms": s, "end_ms": e, "text": "w%d" % i, "language": "Chinese"}), flush=True)
`)
	tr := LocalTranscriber{
		Python: "python3", Script: script, Backend: "ark", Model: "Edge0/ARK-ASR-0.6B",
		Dtype: "float16", SegmentMS: 30000, OverlapMS: 2000, MaxNewTokens: 512,
		Env: []string{"STREAM_ARGS=" + argsLog},
	}
	var got []int64
	err := tr.TranscribeChunks(context.Background(), writePCM(t, 31000), localTestMeta(), []int{2},
		func(result asrinput.Result) error {
			got = append(got, result.Source.SegmentOffsetMS)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != 0 {
		t.Fatalf("emitted windows = %v, want only the uncommitted first window", got)
	}
	recorded, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--stream", "--skip 2"} {
		if !strings.Contains(string(recorded), want) {
			t.Fatalf("runner args missing %q: %s", want, recorded)
		}
	}
}

func TestLocalTranscriberClassifiesCUDAOutOfMemory(t *testing.T) {
	requirePython(t)
	script := writeStub(t, "import sys\nprint('torch.OutOfMemoryError: CUDA out of memory. Tried to allocate 2.00 GiB', file=sys.stderr)\nsys.exit(1)\n")
	tr := LocalTranscriber{Python: "python3", Script: script, Backend: "qwen", Model: "m", Dtype: "float16"}
	err := tr.TranscribeChunks(context.Background(), writePCM(t, 1000), localTestMeta(), nil,
		func(asrinput.Result) error { return nil })
	var runner *RunnerError
	if !errors.As(err, &runner) {
		t.Fatalf("error = %v, want *RunnerError", err)
	}
	if runner.Code != "asr_oom" {
		t.Fatalf("code = %q, want asr_oom", runner.Code)
	}
	if !strings.Contains(err.Error(), "out of memory") {
		t.Fatalf("error lost the runner detail: %v", err)
	}
}

func TestLocalTranscriberMapsLoadAndWindowTimeouts(t *testing.T) {
	requirePython(t)
	loadExit := LocalTranscriber{Python: "python3", Script: writeStub(t, "import sys\nsys.exit(4)\n"), Backend: "ark", Model: "m", Dtype: "float16"}
	err := loadExit.TranscribeChunks(context.Background(), writePCM(t, 1000), localTestMeta(), nil, func(asrinput.Result) error { return nil })
	var runner *RunnerError
	if !errors.As(err, &runner) || runner.Code != "asr_model_load_failed" {
		t.Fatalf("load failure = %v, want asr_model_load_failed", err)
	}
	windowExit := LocalTranscriber{Python: "python3", Script: writeStub(t, "import sys\nsys.exit(5)\n"), Backend: "ark", Model: "m", Dtype: "float16"}
	err = windowExit.TranscribeChunks(context.Background(), writePCM(t, 1000), localTestMeta(), nil, func(asrinput.Result) error { return nil })
	if !errors.As(err, &runner) || runner.Code != "asr_timeout" {
		t.Fatalf("window timeout = %v, want asr_timeout", err)
	}
}

func TestLocalTranscriberStopsOnCallbackError(t *testing.T) {
	requirePython(t)
	script := writeStub(t, `import json, sys
print(json.dumps({"index": 1, "start_ms": 0, "end_ms": 30000, "text": "first"}), flush=True)
print(json.dumps({"index": 2, "start_ms": 28000, "end_ms": 31000, "text": "second"}), flush=True)
`)
	tr := LocalTranscriber{Python: "python3", Script: script, Backend: "ark", Model: "m", Dtype: "float16",
		SegmentMS: 30000, OverlapMS: 2000}
	stop := errors.New("store unavailable")
	calls := 0
	err := tr.TranscribeChunks(context.Background(), writePCM(t, 31000), localTestMeta(), nil,
		func(asrinput.Result) error {
			calls++
			return stop
		})
	if !errors.Is(err, stop) {
		t.Fatalf("error = %v, want the callback error", err)
	}
	if calls != 1 {
		t.Fatalf("callback calls = %d, want the runner stopped after the first error", calls)
	}
}

func TestPlanWindowsRejectsImpossiblePlans(t *testing.T) {
	if _, err := PlanWindows(1000, 0, 0); err == nil {
		t.Fatal("zero window must be rejected")
	}
	if _, err := PlanWindows(1000, 30000, 30000); err == nil {
		t.Fatal("overlap equal to the window must be rejected")
	}
	plan, err := PlanWindows(30000, 30000, 2000)
	if err != nil || len(plan) != 1 {
		t.Fatalf("single window plan = %v, %v", plan, err)
	}
}

// wantTurnTimes asserts the normalized local/global timing quadruple of one
// asrinput.Turn.
func wantTurnTimes(t *testing.T, turn asrinput.Turn, localStart, localEnd, globalStart, globalEnd int64) {
	t.Helper()
	if turn.LocalStartMS == nil || turn.LocalEndMS == nil || turn.GlobalStartMS == nil || turn.GlobalEndMS == nil {
		t.Fatalf("turn %s lost timestamps: %+v", turn.ID, turn)
	}
	if *turn.LocalStartMS != localStart || *turn.LocalEndMS != localEnd ||
		*turn.GlobalStartMS != globalStart || *turn.GlobalEndMS != globalEnd {
		t.Fatalf("turn %s times = %d-%d local, %d-%d global, want %d-%d local, %d-%d global",
			turn.ID, *turn.LocalStartMS, *turn.LocalEndMS, *turn.GlobalStartMS, *turn.GlobalEndMS,
			localStart, localEnd, globalStart, globalEnd)
	}
}

// TestLocalTranscriberWhisperSegmentsMapToTurns pins the shared timestamped
// contract: the whisper runner attaches window-relative segments
// [{start_ms,end_ms,text}] to each window JSON line, and the Go side turns
// each segment into an asrinput.Turn whose global time is the window offset
// plus the relative time. Silence stays a window result with zero turns.
func TestLocalTranscriberWhisperSegmentsMapToTurns(t *testing.T) {
	requirePython(t)
	script := writeStub(t, `import json, os, sys
args = sys.argv[1:]
pcm = args[args.index("--pcm") + 1]
duration = os.path.getsize(pcm) // 32
print(json.dumps({"index": 1, "start_ms": 0, "end_ms": 30000, "text": "hello world", "language": "English",
    "segments": [{"start_ms": 0, "end_ms": 4500, "text": "hello"}, {"start_ms": 5250, "end_ms": 9800, "text": "world"}]}), flush=True)
print(json.dumps({"index": 2, "start_ms": 28000, "end_ms": duration, "text": "", "language": "English",
    "segments": []}), flush=True)
`)
	tr := LocalTranscriber{
		Python: "python3", Script: script, Backend: "whisper",
		Model: "Systran/faster-whisper-large-v3", Revision: "edaa852ec7e145841d8ffdb056a99866b5f0a478",
		Dtype: "float16", SegmentMS: 30000, OverlapMS: 2000,
	}
	var results []asrinput.Result
	err := tr.TranscribeChunks(context.Background(), writePCM(t, 31000), localTestMeta(), nil,
		func(result asrinput.Result) error {
			results = append(results, result)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d, want one immutable result per window", len(results))
	}
	first := results[0]
	if first.Source.Provider != "local-whisper" {
		t.Fatalf("provider = %q, want local-whisper", first.Source.Provider)
	}
	if first.Source.SegmentOffsetMS != 0 || first.Source.SegmentDurationMS != 30000 {
		t.Fatalf("segment = %d+%d, want 0+30000", first.Source.SegmentOffsetMS, first.Source.SegmentDurationMS)
	}
	if len(first.Turns) != 2 {
		t.Fatalf("turns = %d, want two timed turns from the segments", len(first.Turns))
	}
	if first.Turns[0].ID != "local-01-01" || first.Turns[1].ID != "local-01-02" {
		t.Fatalf("turn ids = %q/%q, want local-01-01/local-01-02", first.Turns[0].ID, first.Turns[1].ID)
	}
	if first.Turns[0].OriginalIndex != 1 || first.Turns[1].OriginalIndex != 2 {
		t.Fatalf("original indexes = %d/%d, want stable 1/2", first.Turns[0].OriginalIndex, first.Turns[1].OriginalIndex)
	}
	if first.Turns[0].Text != "hello" || first.Turns[1].Text != "world" {
		t.Fatalf("texts = %q/%q, want the segment texts", first.Turns[0].Text, first.Turns[1].Text)
	}
	wantTurnTimes(t, first.Turns[0], 0, 4500, 0, 4500)
	wantTurnTimes(t, first.Turns[1], 5250, 9800, 5250, 9800)
	if first.Turns[0].Confidence != nil {
		t.Fatal("local ASR must not fabricate confidence")
	}
	if err := asrinput.Validate(first); err != nil {
		t.Fatalf("window 1 result invalid: %v", err)
	}
	second := results[1]
	if second.Source.SegmentID != "segment-02" {
		t.Fatalf("segment id = %q, want segment-02", second.Source.SegmentID)
	}
	if len(second.Turns) != 0 {
		t.Fatalf("turns = %d, want zero turns for silence", len(second.Turns))
	}
	if err := asrinput.Validate(second); err != nil {
		t.Fatalf("silence result invalid: %v", err)
	}
}

// TestLocalTranscriberWhisperSegmentsNonStream pins the same segment
// translation on the single-document (non-stream) path.
func TestLocalTranscriberWhisperSegmentsNonStream(t *testing.T) {
	requirePython(t)
	script := writeStub(t, `import json, sys
print(json.dumps({"language": "English", "windows": [
    {"index": 1, "start_ms": 0, "end_ms": 30000, "text": "hello world",
     "segments": [{"start_ms": 0, "end_ms": 4500, "text": "hello"}, {"start_ms": 5250, "end_ms": 9800, "text": "world"}]},
    {"index": 2, "start_ms": 28000, "end_ms": 31000, "text": "tail",
     "segments": [{"start_ms": 0, "end_ms": 1500, "text": "tail"}]},
]}))
`)
	tr := LocalTranscriber{
		Python: "python3", Script: script, Backend: "whisper",
		Model: "Systran/faster-whisper-large-v3", Revision: "edaa852ec7e145841d8ffdb056a99866b5f0a478",
		Dtype: "float16", SegmentMS: 30000, OverlapMS: 2000,
	}
	results, err := tr.Transcribe(context.Background(), writePCM(t, 31000), localTestMeta())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	first := results[0]
	if first.Source.Provider != "local-whisper" {
		t.Fatalf("provider = %q, want local-whisper", first.Source.Provider)
	}
	if len(first.Turns) != 2 {
		t.Fatalf("turns = %d, want 2", len(first.Turns))
	}
	if first.Turns[0].ID != "local-01-01" || first.Turns[1].ID != "local-01-02" {
		t.Fatalf("turn ids = %q/%q, want local-01-01/local-01-02", first.Turns[0].ID, first.Turns[1].ID)
	}
	wantTurnTimes(t, first.Turns[0], 0, 4500, 0, 4500)
	wantTurnTimes(t, first.Turns[1], 5250, 9800, 5250, 9800)
	if err := asrinput.Validate(first); err != nil {
		t.Fatalf("window 1 result invalid: %v", err)
	}
	second := results[1]
	if len(second.Turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(second.Turns))
	}
	wantTurnTimes(t, second.Turns[0], 0, 1500, 28000, 29500)
	if err := asrinput.Validate(second); err != nil {
		t.Fatalf("window 2 result invalid: %v", err)
	}
}

// TestLocalTranscriberWhisperSilenceEmitsZeroTurns keeps silence honest on
// both paths: the window still commits as one immutable result, with zero
// fabricated turns.
func TestLocalTranscriberWhisperSilenceEmitsZeroTurns(t *testing.T) {
	requirePython(t)
	tr := LocalTranscriber{Python: "python3", Backend: "whisper", Model: "m", Dtype: "float16", SegmentMS: 30000, OverlapMS: 2000}
	tr.Script = writeStub(t, `import json, sys
print(json.dumps({"index": 1, "start_ms": 0, "end_ms": 30000, "text": "", "language": "", "segments": []}), flush=True)
`)
	var got []asrinput.Result
	if err := tr.TranscribeChunks(context.Background(), writePCM(t, 30000), localTestMeta(), nil,
		func(result asrinput.Result) error { got = append(got, result); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("results = %d, want the silent window kept as one result", len(got))
	}
	if len(got[0].Turns) != 0 {
		t.Fatalf("turns = %d, want none for silence", len(got[0].Turns))
	}
	if err := asrinput.Validate(got[0]); err != nil {
		t.Fatalf("silence result invalid: %v", err)
	}
	tr.Script = writeStub(t, `import json, sys
print(json.dumps({"language": "", "windows": [{"index": 1, "start_ms": 0, "end_ms": 30000, "text": "", "segments": []}]}))
`)
	results, err := tr.Transcribe(context.Background(), writePCM(t, 30000), localTestMeta())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || len(results[0].Turns) != 0 {
		t.Fatalf("non-stream silence = %d results with %d turns", len(results), len(results[0].Turns))
	}
	if err := asrinput.Validate(results[0]); err != nil {
		t.Fatalf("silence result invalid: %v", err)
	}
}

// TestLocalTranscriberWhisperRejectsBadSegments covers segment validation:
// bounds must be finite and inside the window, and segments must not overlap
// or repeat. The cases assert rejection itself; exact wording stays free.
func TestLocalTranscriberWhisperRejectsBadSegments(t *testing.T) {
	cases := []struct{ name, segments string }{
		{"negative-start", `[{"start_ms": -1, "end_ms": 1000, "text": "x"}]`},
		{"end-past-window", `[{"start_ms": 29000, "end_ms": 31000, "text": "x"}]`},
		{"empty-span", `[{"start_ms": 100, "end_ms": 100, "text": "x"}]`},
		{"overlap", `[{"start_ms": 0, "end_ms": 5000, "text": "a"}, {"start_ms": 4000, "end_ms": 8000, "text": "b"}]`},
		{"duplicate", `[{"start_ms": 0, "end_ms": 5000, "text": "a"}, {"start_ms": 0, "end_ms": 5000, "text": "a"}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requirePython(t)
			script := writeStub(t, "import json, sys\nprint(json.dumps({'index': 1, 'start_ms': 0, 'end_ms': 30000, 'text': 'w', 'language': '', 'segments': " + tc.segments + "}), flush=True)\n")
			tr := LocalTranscriber{Python: "python3", Script: script, Backend: "whisper", Model: "m", Dtype: "float16", SegmentMS: 30000, OverlapMS: 2000}
			err := tr.TranscribeChunks(context.Background(), writePCM(t, 31000), localTestMeta(), nil,
				func(asrinput.Result) error { return nil })
			if err == nil {
				t.Fatalf("bad segments %q accepted", tc.name)
			}
		})
	}
}

// TestLocalTranscriberWhisperRejectsBadSegmentsNonStream pins segment
// validation on the non-stream path too.
func TestLocalTranscriberWhisperRejectsBadSegmentsNonStream(t *testing.T) {
	requirePython(t)
	script := writeStub(t, `import json, sys
print(json.dumps({"windows": [{"index": 1, "start_ms": 0, "end_ms": 30000, "text": "w",
    "segments": [{"start_ms": 0, "end_ms": 5000, "text": "a"}, {"start_ms": 0, "end_ms": 5000, "text": "a"}]}]}))
`)
	tr := LocalTranscriber{Python: "python3", Script: script, Backend: "whisper", Model: "m", Dtype: "float16", SegmentMS: 30000, OverlapMS: 2000}
	if _, err := tr.Transcribe(context.Background(), writePCM(t, 31000), localTestMeta()); err == nil || !strings.Contains(err.Error(), "overlaps the previous segment") {
		t.Fatalf("error = %v, want duplicate segment rejection", err)
	}
}

// TestLocalTranscriberWhisperWindowWithoutSegmentsKeepsOneTurn pins the
// compatibility fallback: whisper windows without a segments array behave
// exactly like the ark/qwen one-turn output.
func TestLocalTranscriberWhisperWindowWithoutSegmentsKeepsOneTurn(t *testing.T) {
	requirePython(t)
	script := writeStub(t, `import json, sys
print(json.dumps({"language": "", "windows": [
    {"index": 1, "start_ms": 0, "end_ms": 1000, "text": "  legacy one turn  "},
]}))
`)
	tr := LocalTranscriber{Python: "python3", Script: script, Backend: "whisper", Model: "m", Dtype: "float16"}
	results, err := tr.Transcribe(context.Background(), writePCM(t, 1000), localTestMeta())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || len(results[0].Turns) != 1 {
		t.Fatalf("results/turns = %d/%d, want the one-turn window fallback", len(results), len(results[0].Turns))
	}
	turn := results[0].Turns[0]
	if turn.ID != "local-01" || turn.OriginalIndex != 1 || turn.Text != "legacy one turn" {
		t.Fatalf("turn = %+v", turn)
	}
	if err := asrinput.Validate(results[0]); err != nil {
		t.Fatalf("fallback result invalid: %v", err)
	}
}

// TestLocalTranscriberWhisperSkipResumeKeepsSegments pins skip/resume with
// segments: skipped windows are not decoded, committed contract fields stay
// untouched, and uncommitted windows still emit their timed turns.
func TestLocalTranscriberWhisperSkipResumeKeepsSegments(t *testing.T) {
	requirePython(t)
	argsLog := filepath.Join(t.TempDir(), "args.txt")
	script := writeStub(t, `import json, os, sys
args = sys.argv[1:]
pcm = args[args.index("--pcm") + 1]
duration = os.path.getsize(pcm) // 32
skip = set()
if "--skip" in args:
    skip = {int(x) for x in args[args.index("--skip") + 1].split(",") if x}
open(os.environ["STREAM_ARGS"], "w").write(" ".join(args))
for i, (s, e) in enumerate([(0, 30000), (28000, duration)], 1):
    if i in skip:
        continue
    segments = [{"start_ms": 0, "end_ms": 4500, "text": "hello"}, {"start_ms": 5250, "end_ms": 9800, "text": "world"}] if i == 1 else [{"start_ms": 0, "end_ms": 1500, "text": "tail"}]
    print(json.dumps({"index": i, "start_ms": s, "end_ms": e, "text": "w%d" % i, "language": "English", "segments": segments}), flush=True)
`)
	tr := LocalTranscriber{
		Python: "python3", Script: script, Backend: "whisper", Model: "Systran/faster-whisper-large-v3",
		Dtype: "float16", SegmentMS: 30000, OverlapMS: 2000, Env: []string{"STREAM_ARGS=" + argsLog},
	}
	var got []asrinput.Result
	err := tr.TranscribeChunks(context.Background(), writePCM(t, 31000), localTestMeta(), []int{2},
		func(result asrinput.Result) error {
			got = append(got, result)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0].Turns) != 2 {
		t.Fatalf("results = %d turns = %d, want 1 result with 2 segment turns", len(got), len(got[0].Turns))
	}
	if got[0].ContractVersion != asrinput.ContractVersion || got[0].Source.SegmentID != "segment-01" {
		t.Fatalf("window contract changed: %+v", got[0].Source)
	}
	recorded, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--stream", "--skip 2"} {
		if !strings.Contains(string(recorded), want) {
			t.Fatalf("runner args missing %q: %s", want, recorded)
		}
	}
}
