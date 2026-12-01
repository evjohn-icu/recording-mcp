package asrprovider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectTranscriberLocalBackends(t *testing.T) {
	for _, tc := range []struct{ provider, backend, wantModel, wantRevision string }{
		{"ark", "ark", "Edge0/ARK-ASR-0.6B", defaultARKRevision},
		{"qwen", "qwen", "Qwen/Qwen3-ASR-1.7B", defaultQwenRevision},
		{"local", "qwen", "Qwen/Qwen3-ASR-1.7B", defaultQwenRevision},
	} {
		tr, err := SelectTranscriber(TranscriberConfig{
			Provider: tc.provider, LocalBackend: tc.backend, Python: "python3",
			Dtype: "float16", Device: "cuda:0", WindowMS: 30000, OverlapMS: 2000,
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.provider, err)
		}
		local, ok := tr.(*LocalTranscriber)
		if !ok {
			t.Fatalf("%s: got %T, want *LocalTranscriber", tc.provider, tr)
		}
		if local.Model != tc.wantModel || local.Backend != tc.backend {
			t.Fatalf("%s: backend=%q model=%q", tc.provider, local.Backend, local.Model)
		}
		if local.Revision != tc.wantRevision {
			t.Fatalf("%s: revision=%q, want %q", tc.provider, local.Revision, tc.wantRevision)
		}
		if local.Dtype != "float16" || local.SegmentMS != 30000 || local.OverlapMS != 2000 {
			t.Fatalf("%s: config lost: %+v", tc.provider, local)
		}
	}
}

func TestSelectTranscriberRejectsBadLocalConfig(t *testing.T) {
	// whisper is a valid local backend now; an unknown family is still rejected.
	if _, err := SelectTranscriber(TranscriberConfig{Provider: "local", LocalBackend: "gpt2", Python: "python3"}); err == nil || !strings.Contains(err.Error(), "requires --asr-backend") {
		t.Fatalf("error = %v, want backend validation", err)
	}
	if _, err := SelectTranscriber(TranscriberConfig{Provider: "ark", Python: "python3", Dtype: "bfloat16"}); err == nil || !strings.Contains(err.Error(), "float16 only") {
		t.Fatalf("error = %v, want dtype validation", err)
	}
	if _, err := SelectTranscriber(TranscriberConfig{Provider: "ark", Python: "python3", WindowMS: 2000, OverlapMS: 2000}); err == nil || !strings.Contains(err.Error(), "asr-overlap-ms") {
		t.Fatalf("error = %v, want overlap validation", err)
	}
	if _, err := SelectTranscriber(TranscriberConfig{Provider: "ark", Python: "python3", Model: "custom/model"}); err == nil || !strings.Contains(err.Error(), "not pinned") {
		t.Fatalf("error = %v, want unpinned custom model rejection", err)
	}
}

func TestSelectTranscriberProbesPythonAndScript(t *testing.T) {
	if _, err := SelectTranscriber(TranscriberConfig{
		Provider: "ark", Python: "python3", Script: filepath.Join(t.TempDir(), "missing.py"), ProbePython: true,
	}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("error = %v, want missing script", err)
	}
	script := filepath.Join(t.TempDir(), "runner.py")
	if err := os.WriteFile(script, []byte("print('{}')\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	interpreter := filepath.Join(t.TempDir(), "python-fake")
	if err := os.WriteFile(interpreter, []byte("#!/bin/sh\necho torch,transformers\n exit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := SelectTranscriber(TranscriberConfig{
		Provider: "ark", Python: interpreter, Script: script, ProbePython: true,
	})
	if err == nil || !strings.Contains(err.Error(), "missing modules") {
		t.Fatalf("error = %v, want missing modules", err)
	}
}

// TestSelectTranscriberWhisperBuiltins pins the whisper backend's built-in
// model aliases: large-v3 (default) and turbo resolve to the canonical pinned
// faster-whisper repositories, canonical repository ids keep their pin, and a
// local model directory passes through unpinned.
func TestSelectTranscriberWhisperBuiltins(t *testing.T) {
	for _, tc := range []struct {
		name, provider, backend, model, wantModel, wantRevision string
	}{
		{"provider-default", "whisper", "", "", "Systran/faster-whisper-large-v3", "edaa852ec7e145841d8ffdb056a99866b5f0a478"},
		{"alias-large-v3", "whisper", "", "large-v3", "Systran/faster-whisper-large-v3", "edaa852ec7e145841d8ffdb056a99866b5f0a478"},
		{"alias-turbo", "whisper", "", "turbo", "mobiuslabsgmbh/faster-whisper-large-v3-turbo", "0a363e9161cbc7ed1431c9597a8ceaf0c4f78fcf"},
		{"canonical-large-v3", "whisper", "", "Systran/faster-whisper-large-v3", "Systran/faster-whisper-large-v3", "edaa852ec7e145841d8ffdb056a99866b5f0a478"},
		{"canonical-turbo", "whisper", "", "mobiuslabsgmbh/faster-whisper-large-v3-turbo", "mobiuslabsgmbh/faster-whisper-large-v3-turbo", "0a363e9161cbc7ed1431c9597a8ceaf0c4f78fcf"},
		{"local-provider-backend", "local", "whisper", "turbo", "mobiuslabsgmbh/faster-whisper-large-v3-turbo", "0a363e9161cbc7ed1431c9597a8ceaf0c4f78fcf"},
	} {
		tr, err := SelectTranscriber(TranscriberConfig{
			Provider: tc.provider, LocalBackend: tc.backend, Model: tc.model, Python: "python3",
			Dtype: "float16", Device: "cuda:0", WindowMS: 30000, OverlapMS: 2000,
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		local, ok := tr.(*LocalTranscriber)
		if !ok {
			t.Fatalf("%s: got %T, want *LocalTranscriber", tc.name, tr)
		}
		if local.Backend != "whisper" {
			t.Fatalf("%s: backend = %q, want whisper", tc.name, local.Backend)
		}
		if local.Model != tc.wantModel || local.Revision != tc.wantRevision {
			t.Fatalf("%s: model = %q@%q, want %q@%q", tc.name, local.Model, local.Revision, tc.wantModel, tc.wantRevision)
		}
		if local.Dtype != "float16" {
			t.Fatalf("%s: dtype = %q, want the float16 default", tc.name, local.Dtype)
		}
	}
	localDir := t.TempDir()
	tr, err := SelectTranscriber(TranscriberConfig{
		Provider: "whisper", Model: localDir, Python: "python3",
		Dtype: "float16", WindowMS: 30000,
	})
	if err != nil {
		t.Fatalf("local model dir: %v", err)
	}
	local := tr.(*LocalTranscriber)
	if local.Model != localDir || local.Revision != "" {
		t.Fatalf("local dir = %q@%q, want the directory passed through unpinned", local.Model, local.Revision)
	}
}

// TestSelectTranscriberWhisperDtype pins the dtype rules: float16 default,
// int8_float16 accepted only for whisper (CTranslate2), everything else
// rejected; ark/qwen keep the float16-only restriction.
func TestSelectTranscriberWhisperDtype(t *testing.T) {
	tr, err := SelectTranscriber(TranscriberConfig{
		Provider: "whisper", Python: "python3", Dtype: "int8_float16", WindowMS: 30000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.(*LocalTranscriber).Dtype; got != "int8_float16" {
		t.Fatalf("dtype = %q, want int8_float16", got)
	}
	for _, dtype := range []string{"int8", "bfloat16", "int8_bfloat16"} {
		if _, err := SelectTranscriber(TranscriberConfig{Provider: "whisper", Python: "python3", Dtype: dtype}); err == nil || !strings.Contains(err.Error(), "int8_float16") {
			t.Fatalf("whisper dtype %q: error = %v, want the int8_float16 message", dtype, err)
		}
	}
	if _, err := SelectTranscriber(TranscriberConfig{Provider: "ark", Python: "python3", Dtype: "int8_float16"}); err == nil || !strings.Contains(err.Error(), "float16 only") {
		t.Fatalf("ark int8_float16: error = %v, want float16 only", err)
	}
	if _, err := SelectTranscriber(TranscriberConfig{Provider: "whisper", Python: "python3"}); err != nil {
		t.Fatalf("default dtype: %v", err)
	}
}

// TestSelectTranscriberWhisperRejectsUnpinned keeps the pin discipline: a
// non-canonical remote whisper id without a revision is rejected.
func TestSelectTranscriberWhisperRejectsUnpinned(t *testing.T) {
	_, err := SelectTranscriber(TranscriberConfig{Provider: "whisper", Model: "Systran/faster-whisper-medium", Python: "python3"})
	if err == nil || !strings.Contains(err.Error(), "not pinned") {
		t.Fatalf("error = %v, want unpinned custom model rejection", err)
	}
}

// TestSelectTranscriberWhisperPrefersWhisperVenv proves the whisper backend
// never reuses the torch venv: .venv-whisper wins when present, and without it
// the fallback is the system python3 (whose probe reports the real missing
// modules) rather than .venv-asr.
func TestSelectTranscriberWhisperPrefersWhisperVenv(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, dir := range []string{".venv-whisper/bin", ".venv-asr/bin"} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "python"), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	whisper, err := SelectTranscriber(TranscriberConfig{Provider: "whisper", Dtype: "float16", WindowMS: 30000})
	if err != nil {
		t.Fatal(err)
	}
	if got := whisper.(*LocalTranscriber).Python; got != filepath.Join(".venv-whisper", "bin", "python") {
		t.Fatalf("whisper python = %q, want .venv-whisper/bin/python", got)
	}
	qwen, err := SelectTranscriber(TranscriberConfig{Provider: "qwen", Dtype: "float16", WindowMS: 30000})
	if err != nil {
		t.Fatal(err)
	}
	if got := qwen.(*LocalTranscriber).Python; got != filepath.Join(".venv-asr", "bin", "python") {
		t.Fatalf("qwen python = %q, want .venv-asr/bin/python", got)
	}
	if err := os.RemoveAll(".venv-whisper"); err != nil {
		t.Fatal(err)
	}
	fallback, err := SelectTranscriber(TranscriberConfig{Provider: "whisper", Dtype: "float16", WindowMS: 30000})
	if err != nil {
		t.Fatal(err)
	}
	if got := fallback.(*LocalTranscriber).Python; got != "python3" {
		t.Fatalf("fallback python = %q, want python3 instead of the torch venv", got)
	}
}

// TestSelectTranscriberWhisperProbeModules pins the module list per backend:
// whisper probes faster_whisper/ctranslate2/numpy (never torch), and a failed
// probe points at .venv-whisper.
func TestSelectTranscriberWhisperProbeModules(t *testing.T) {
	script := filepath.Join(t.TempDir(), "runner.py")
	if err := os.WriteFile(script, []byte("print('{}')\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(t.TempDir(), "capture.txt")
	t.Setenv("LOCAL_ASR_PROBE_CAPTURE", capture)
	interpreter := filepath.Join(t.TempDir(), "python-fake")
	if err := os.WriteFile(interpreter, []byte("#!/bin/sh\nprintf '%s' \"$2\" > \"$LOCAL_ASR_PROBE_CAPTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := SelectTranscriber(TranscriberConfig{Provider: "whisper", Python: interpreter, Script: script, ProbePython: true}); err != nil {
		t.Fatalf("whisper probe with all modules: %v", err)
	}
	code, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"faster_whisper"`, `"ctranslate2"`, `"numpy"`} {
		if !strings.Contains(string(code), want) {
			t.Fatalf("whisper probe missing %s: %s", want, code)
		}
	}
	for _, banned := range []string{"torch", "qwen_asr"} {
		if strings.Contains(string(code), banned) {
			t.Fatalf("whisper probe must not require %s: %s", banned, code)
		}
	}
	missing := filepath.Join(t.TempDir(), "python-fake-missing")
	if err := os.WriteFile(missing, []byte("#!/bin/sh\necho faster_whisper\n exit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = SelectTranscriber(TranscriberConfig{Provider: "whisper", Python: missing, Script: script, ProbePython: true})
	if err == nil || !strings.Contains(err.Error(), ".venv-whisper") || !strings.Contains(err.Error(), "faster_whisper") {
		t.Fatalf("error = %v, want .venv-whisper hint naming faster_whisper", err)
	}
}

// TestIsLocalProviderWhisper keeps whisper degradable at startup like the
// other local backends.
func TestIsLocalProviderWhisper(t *testing.T) {
	if !IsLocalProvider("whisper") || !IsLocalProvider("WHISPER") || !IsLocalProvider("local") {
		t.Fatal("whisper must count as a local provider")
	}
	if IsLocalProvider("doubao") {
		t.Fatal("doubao stays a remote provider")
	}
}
