//go:build linux

package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The script replaces itself with sleep so the recorded PID is the exact
// process CommandContext must kill and reap. The finite sleep bounds regressions.
func TestDecoderDeadlineReapsHungFFmpeg(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "audio.pcm")
	pidPath := filepath.Join(dir, "decoder.pid")
	t.Setenv("DECODER_TEST_PID", pidPath)
	fake := filepath.Join(dir, "ffmpeg")
	if err := os.WriteFile(fake, []byte(`#!/bin/sh
for output do :; done
printf partial > "$output"
printf '%s\n' "$$" > "$DECODER_TEST_PID"
exec sleep 10
`), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := (FFmpegDecoder{FFmpeg: fake}).toPCM(context.Background(), "synthetic", dst, time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 8*time.Second {
		t.Fatalf("hung decode returned %v after %v", err, time.Since(start))
	}
	pid, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join("/proc", strings.TrimSpace(string(pid)))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("decoder PID %s was not reaped: %v", pid, err)
	}
	if _, err := os.Stat(dst + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial PCM remains: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "previous" {
		t.Fatalf("published PCM = %q, err = %v", got, err)
	}
}

func TestDecoderCancellationClosesProbePipe(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "ffprobe")
	pidPath := filepath.Join(dir, "probe.pid")
	t.Setenv("DECODER_TEST_PID", pidPath)
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho $$ > \"$DECODER_TEST_PID\"\nexec sleep 10\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (FFmpegDecoder{FFprobe: fake}).Probe(ctx, "synthetic")
		done <- err
	}()
	var pid int
	for end := time.Now().Add(3 * time.Second); pid == 0; {
		if time.Now().After(end) {
			t.Fatal("probe did not start")
		}
		data, _ := os.ReadFile(pidPath)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		if pid == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	// Keep a duplicate writer alive like a descendant that inherited stderr,
	// without orphaning a process in the test environment.
	writer, err := os.OpenFile(filepath.Join("/proc", strconv.Itoa(pid), "fd", "2"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled probe returned %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("probe waited for inherited stderr after cancellation")
	}
}
