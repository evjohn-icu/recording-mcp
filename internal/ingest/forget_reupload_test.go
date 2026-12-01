package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"recordingmcp/internal/audioanalysis"
	"recordingmcp/internal/memory"
	"testing"
)

func TestForgottenConversationReuploadIsRejected(t *testing.T) {
	env := newTestEnv(t, nil)
	data := []byte("synthetic forgotten upload")
	accepted, err := env.importFile("fixture.wav", data)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	req := memory.ForgetRequest{Scope: "conversation", ConversationID: accepted.ConversationID}
	preview, err := env.store.PreviewForget(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	req.ExpectedState = preview.ExpectedState
	forgotten, err := env.store.CommitForget(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if forgotten.TombstoneID == "" {
		t.Fatal("missing fence")
	}
	// External audio cleanup is normally performed by app.Service. Remove only
	// this synthetic source so a rejected reupload cannot hide behind an old file.
	entries, err := filepath.Glob(filepath.Join(env.audio, "imports", "import:*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range entries {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	_, err = env.importFile("fixture.wav", data)
	var rejected *Error
	if !errors.As(err, &rejected) || rejected.Code != audioanalysis.CodeBarrierBlocked {
		t.Fatalf("reupload err=%v", err)
	}
	for _, table := range []string{"conversations", "recordings"} {
		if n := env.count("SELECT count(*) FROM " + table); n != 0 {
			t.Fatalf("recreated %s: %d", table, n)
		}
	}
	entries, err = filepath.Glob(filepath.Join(env.audio, "imports", "import:*"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("recreated files=%v err=%v", entries, err)
	}
	if job := env.job(accepted.JobID); job.Status != "cancelled" {
		t.Fatalf("forgotten job=%s", job.Status)
	}
}
