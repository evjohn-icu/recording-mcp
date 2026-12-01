package asrprovider

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"recordingmcp/internal/asrinput"
)

// TestWhisperTwoSpeakerFixtureEndToEnd is the multi-speaker timing regression
// for the whisper backend: it runs the real pinned faster-whisper model on the
// synthetic two-speaker fixture (six speaker rounds with ~750ms gaps) and
// asserts the window→turn translation preserves real word-gap boundaries, so
// downstream diarization does not collapse every speaker into one unknown
// turn. The run needs .venv-whisper, the pinned model and a CUDA GPU, so it
// only executes when WHISPER_E2E=1 and never on the default test path:
//
//	WHISPER_E2E=1 go test ./internal/asrprovider -run TestWhisperTwoSpeakerFixtureEndToEnd
//
// Uses only the synthetic fixture under artifacts/whisper-2070-20261129; no
// user recordings are touched.
func TestWhisperTwoSpeakerFixtureEndToEnd(t *testing.T) {
	if os.Getenv("WHISPER_E2E") == "" {
		t.Skip("set WHISPER_E2E=1 on a CUDA host with the pinned model and .venv-whisper")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(root, ".venv-whisper", "bin", "python")
	if _, err := os.Stat(python); err != nil {
		t.Skipf(".venv-whisper not found: %v", err)
	}
	wav := filepath.Join(root, "artifacts", "whisper-2070-20261129", "speaker", "audio", "two", "two_speakers_16k.wav")
	if _, err := os.Stat(wav); err != nil {
		t.Skipf("two-speaker fixture not found: %v", err)
	}
	pcm := filepath.Join(t.TempDir(), "two.pcm")
	convert := exec.Command("python3", "-c", `import sys, wave
with wave.open(sys.argv[1], "rb") as w:
    if (w.getframerate(), w.getnchannels(), w.getsampwidth()) != (16000, 1, 2):
        raise SystemExit("fixture must be 16 kHz mono S16LE")
    open(sys.argv[2], "wb").write(w.readframes(w.getnframes()))
`, wav, pcm)
	if out, err := convert.CombinedOutput(); err != nil {
		t.Fatalf("convert fixture wav to pcm: %v: %s", err, out)
	}
	tr, err := SelectTranscriber(TranscriberConfig{
		Provider: "whisper", Python: python, Dtype: "float16", Device: "cuda:0",
		WindowMS: 30000, OverlapMS: 2000,
		Timeout: 15 * time.Minute, LoadTimeout: 15 * time.Minute, WindowTimeout: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	results, err := tr.Transcribe(context.Background(), pcm, localTestMeta())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("windows = %d, want 2 for the 38s fixture", len(results))
	}
	turns := 0
	for i, result := range results {
		if err := asrinput.Validate(result); err != nil {
			t.Fatalf("window %d: %v", i+1, err)
		}
		if result.Source.Provider != "local-whisper" {
			t.Fatalf("window %d provider = %q, want local-whisper", i+1, result.Source.Provider)
		}
		if result.Source.Model == nil || *result.Source.Model != "Systran/faster-whisper-large-v3" {
			t.Fatalf("window %d model = %v, want the large-v3 alias resolution", i+1, result.Source.Model)
		}
		for _, turn := range result.Turns {
			turns++
			if turn.Text == "" {
				t.Fatalf("window %d turn %s fabricated empty text", i+1, turn.ID)
			}
			if turn.GlobalStartMS == nil || turn.GlobalEndMS == nil {
				t.Fatalf("window %d turn %s lost global timestamps", i+1, turn.ID)
			}
			if *turn.GlobalEndMS <= *turn.GlobalStartMS || *turn.GlobalEndMS > 38041 {
				t.Fatalf("window %d turn %s has global bounds %d-%dms outside the 38s fixture",
					i+1, turn.ID, *turn.GlobalStartMS, *turn.GlobalEndMS)
			}
		}
	}
	if turns < 6 {
		t.Fatalf("turns = %d, want >= 6 speaker rounds from the word-gap split (500ms default threshold)", turns)
	}
}
