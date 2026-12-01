package asrprovider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The backend-aware CUDA probe contract (docs/productization/local-asr.md):
// CPU devices short-circuit, whisper is probed through ctranslate2 (its venv
// has no torch), the selected CUDA index must exist, float16 support is
// validated against ctranslate2.get_supported_compute_types, and ark/qwen
// keep the torch probe.

func TestProbeLocalCUDAForBackendCPUShortCircuits(t *testing.T) {
	// The interpreter path does not exist: reaching it would fail the probe,
	// so nil proves CPU devices never spawn a child.
	if err := ProbeLocalCUDAForBackend(filepath.Join(t.TempDir(), "missing-python"), "cpu", "whisper"); err != nil {
		t.Fatalf("cpu probe = %v, want nil without touching the interpreter", err)
	}
}

func TestProbeLocalCUDAForBackendWhisperMissingModules(t *testing.T) {
	python := filepath.Join(t.TempDir(), "python-fake")
	if err := os.WriteFile(python, []byte("#!/bin/sh\necho faster_whisper\n exit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := ProbeLocalCUDAForBackend(python, "cuda:0", "whisper")
	if err == nil || !strings.Contains(err.Error(), "faster_whisper") || !strings.Contains(err.Error(), ".venv-whisper") {
		t.Fatalf("error = %v, want missing faster_whisper with .venv-whisper hint", err)
	}
}

func TestProbeLocalCUDAForBackendWhisperSuccess(t *testing.T) {
	python := filepath.Join(t.TempDir(), "python-fake")
	if err := os.WriteFile(python, []byte("#!/bin/sh\necho devices=1\necho types=int8,float16\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ProbeLocalCUDAForBackend(python, "cuda:0", "whisper"); err != nil {
		t.Fatalf("probe = %v, want nil", err)
	}
}

func TestProbeLocalCUDAForBackendWhisperRequiresFloat16(t *testing.T) {
	python := filepath.Join(t.TempDir(), "python-fake")
	if err := os.WriteFile(python, []byte("#!/bin/sh\necho devices=1\necho types=int8\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := ProbeLocalCUDAForBackend(python, "cuda:0", "whisper")
	if err == nil || !strings.Contains(err.Error(), "float16 not supported") {
		t.Fatalf("error = %v, want float16 support validation", err)
	}
}

func TestProbeLocalCUDAForBackendWhisperDeviceIndex(t *testing.T) {
	python := filepath.Join(t.TempDir(), "python-fake")
	if err := os.WriteFile(python, []byte("#!/bin/sh\necho devices=1\necho types=int8,float16\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := ProbeLocalCUDAForBackend(python, "cuda:1", "whisper")
	if err == nil || !strings.Contains(err.Error(), "cuda:1") {
		t.Fatalf("error = %v, want device index failure for cuda:1", err)
	}
}

func TestProbeLocalCUDAForBackendUnreadableOutput(t *testing.T) {
	python := filepath.Join(t.TempDir(), "python-fake")
	if err := os.WriteFile(python, []byte("#!/bin/sh\necho garbage\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := ProbeLocalCUDAForBackend(python, "cuda:0", "whisper")
	if err == nil || !strings.Contains(err.Error(), "unreadable ctranslate2 probe output") {
		t.Fatalf("error = %v, want unreadable output failure", err)
	}
}

// TestProbeLocalCUDAForBackendArkKeepsTorchProbe proves the torch path is
// delegated untouched for ark/qwen.
func TestProbeLocalCUDAForBackendArkKeepsTorchProbe(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "capture.txt")
	t.Setenv("LOCAL_ASR_PROBE_CAPTURE", capture)
	python := filepath.Join(t.TempDir(), "python-fake")
	if err := os.WriteFile(python, []byte("#!/bin/sh\nprintf '%s' \"$2\" > \"$LOCAL_ASR_PROBE_CAPTURE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ProbeLocalCUDAForBackend(python, "cuda:0", "ark"); err != nil {
		t.Fatal(err)
	}
	code, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(code), "torch") || !strings.Contains(string(code), "cuda.is_available") {
		t.Fatalf("ark probe code = %q, want the torch CUDA check", code)
	}
}
