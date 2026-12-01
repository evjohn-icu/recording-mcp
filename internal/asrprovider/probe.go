package asrprovider

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ProbeLocalCUDA verifies the configured interpreter can actually reach the
// GPU before jobs are queued. CPU devices return nil: there is nothing to probe.
func ProbeLocalCUDA(python, device string) error {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(device)), "cuda") {
		return nil
	}
	if strings.TrimSpace(python) == "" {
		python = "python3"
	}
	code := "import torch\n" +
		"assert torch.cuda.is_available(), 'torch.cuda.is_available() is false'\n" +
		"print(torch.cuda.get_device_name(0))\n"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, python, "-c", code).CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = "interpreter did not start"
		}
		return fmt.Errorf("cloudsync: local ASR CUDA probe failed on %s: %s: %w", device, detail, err)
	}
	return nil
}

// ProbeLocalCUDAForBackend verifies GPU reachability with the module stack the
// backend actually runs (docs/productization/local-asr.md): torch for
// ark/qwen, ctranslate2 for whisper — the whisper venv has no torch, so the
// torch-only probe would fail it wrongly. CPU devices return nil. For
// whisper, the probe checks the selected CUDA index through
// ctranslate2.get_cuda_device_count() and requires float16 support in
// ctranslate2.get_supported_compute_types for that index; int8_float16
// additionally needs int8, which CTranslate2 rejects at model load with a
// clear error.
func ProbeLocalCUDAForBackend(python, device, backend string) error {
	if strings.ToLower(strings.TrimSpace(backend)) != "whisper" {
		return ProbeLocalCUDA(python, device)
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(device)), "cuda") {
		return nil
	}
	if strings.TrimSpace(python) == "" {
		python = "python3"
	}
	index := 0
	if _, rest, ok := strings.Cut(device, ":"); ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			return fmt.Errorf("cloudsync: local ASR CUDA probe failed on %s: invalid CUDA device index: %w", device, err)
		}
		index = parsed
	}
	code := "import ctranslate2\n" +
		"count = ctranslate2.get_cuda_device_count()\n" +
		"print('devices=%d' % count)\n" +
		"types = ctranslate2.get_supported_compute_types('cuda', device_index=" + strconv.Itoa(index) + ")\n" +
		"print('types=' + ','.join(sorted(types)))\n"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, python, "-c", code).CombinedOutput()
	detail := strings.TrimSpace(string(out))
	if err != nil {
		if detail == "" {
			detail = "interpreter did not start"
		}
		return fmt.Errorf("cloudsync: local ASR CUDA probe failed on %s (ctranslate2): %s; create .venv-whisper per docs/productization/local-asr.md: %w", device, detail, err)
	}
	if err := checkWhisperProbeOutput(device, index, detail); err != nil {
		return err
	}
	return nil
}

// checkWhisperProbeOutput validates the device count and compute types the
// whisper probe printed for the requested CUDA index.
func checkWhisperProbeOutput(device string, index int, detail string) error {
	devices := -1
	types := ""
	for _, line := range strings.Split(detail, "\n") {
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, "devices="); ok {
			if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
				devices = parsed
			}
		}
		if value, ok := strings.CutPrefix(line, "types="); ok {
			types = strings.TrimSpace(value)
		}
	}
	if devices < 0 {
		return fmt.Errorf("cloudsync: local ASR CUDA probe failed on %s: unreadable ctranslate2 probe output: %s", device, detail)
	}
	if devices <= index {
		return fmt.Errorf("cloudsync: local ASR CUDA probe failed on %s: %d CUDA device(s) visible, cannot use %s", device, devices, device)
	}
	supported := map[string]bool{}
	for _, kind := range strings.Split(types, ",") {
		supported[strings.TrimSpace(kind)] = true
	}
	if !supported["float16"] {
		return fmt.Errorf("cloudsync: local ASR CUDA probe failed on %s: float16 not supported (ctranslate2 compute types: %s)", device, types)
	}
	return nil
}

// GPUInfo reads the first GPU's name and memory through nvidia-smi. An absent
// binary or a CPU host returns empty/zero values, which the heartbeat reports
// as "no GPU" rather than an error.
func GPUInfo() (string, int, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi",
		"--query-gpu=name,memory.total,memory.free", "--format=csv,noheader,nounits", "-i", "0").Output()
	if err != nil {
		return "", 0, 0
	}
	fields := strings.Split(strings.TrimSpace(string(out)), ",")
	if len(fields) != 3 {
		return "", 0, 0
	}
	name := strings.TrimSpace(fields[0])
	total, err := strconv.Atoi(strings.TrimSpace(fields[1]))
	if err != nil {
		return name, 0, 0
	}
	free, err := strconv.Atoi(strings.TrimSpace(fields[2]))
	if err != nil {
		return name, total, 0
	}
	return name, total, free
}
