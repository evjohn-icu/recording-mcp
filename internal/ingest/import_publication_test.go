package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/asrprovider"
	"recordingmcp/internal/memory"
)

func TestImportRollsBackPublishedAudio(t *testing.T) {
	for _, failure := range []string{"enqueue", "commit", "cancel"} {
		t.Run(failure, func(t *testing.T) {
			env := newTestEnv(t, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var inject string
			switch failure {
			case "enqueue":
				inject = `CREATE TRIGGER reject_job BEFORE INSERT ON processing_jobs BEGIN SELECT RAISE(ABORT,'synthetic enqueue rejection'); END`
			case "commit":
				inject = `CREATE TABLE missing_parent(id INTEGER PRIMARY KEY);
				CREATE TABLE deferred_child(id INTEGER REFERENCES missing_parent(id) DEFERRABLE INITIALLY DEFERRED);
				CREATE TRIGGER reject_commit AFTER INSERT ON processing_jobs BEGIN INSERT INTO deferred_child VALUES (1); END`
			case "cancel":
				env.svc.now = func() time.Time { cancel(); return time.Now() }
			}
			if inject != "" {
				if _, err := env.store.DB().Exec(inject); err != nil {
					t.Fatal(err)
				}
			}
			body := []byte("synthetic upload rollback")
			_, err := env.svc.Import(ctx, bytes.NewReader(body), "rollback.wav", int64(len(body)))
			if err == nil {
				t.Fatal("import accepted despite injected failure")
			}
			if failure == "commit" && !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
				t.Fatalf("expected deferred constraint failure at commit, got %v", err)
			}
			if sources, err := filepath.Glob(filepath.Join(env.audio, "imports", "import:*")); err != nil || len(sources) != 0 {
				t.Errorf("rejected upload left final audio: %v, err=%v", sources, err)
			}
			for _, table := range []string{"conversations", "recordings", "processing_jobs"} {
				if n := env.count("SELECT count(*) FROM " + table); n != 0 {
					t.Errorf("rejected upload left %d rows in %s", n, table)
				}
			}
		})
	}
}

type signallingDecoder struct {
	fakeDecoder
	probed chan struct{}
}

func (d *signallingDecoder) Probe(ctx context.Context, path string) (AudioInfo, error) {
	close(d.probed)
	return d.fakeDecoder.Probe(ctx, path)
}

func TestImportConcurrentRetryPreservesAcceptedAudio(t *testing.T) {
	for _, retryName := range []string{"retry.wav", "retry.flac"} {
		t.Run(retryName, func(t *testing.T) {
			env := newTestEnv(t, nil)
			store, err := memory.Open(env.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			decoder := &signallingDecoder{probed: make(chan struct{})}
			retry, err := New(Config{Store: store, DB: store.DB(), AudioDir: env.audio, Decoder: decoder,
				Transcription: asrprovider.FixtureTranscriber{}, ASRProvider: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			inTransaction := make(chan struct{})
			env.svc.now = func() time.Time {
				close(inTransaction)
				<-decoder.probed
				cancel()
				return time.Now()
			}
			body := []byte("synthetic concurrent upload")
			failed := make(chan error, 1)
			go func() {
				_, err := env.svc.Import(ctx, bytes.NewReader(body), "first.wav", int64(len(body)))
				failed <- err
			}()
			select {
			case <-inTransaction:
			case err := <-failed:
				t.Fatalf("first upload failed before enqueue: %v", err)
			}
			accepted, err := retry.Import(context.Background(), bytes.NewReader(body), retryName, int64(len(body)))
			if err != nil {
				t.Fatal(err)
			}
			if err := <-failed; !errors.Is(err, context.Canceled) {
				t.Fatalf("first upload error = %v", err)
			}
			var payload ingestPayload
			if err := json.Unmarshal([]byte(env.job(accepted.JobID).PayloadJSON), &payload); err != nil {
				t.Fatal(err)
			}
			stored, err := os.ReadFile(filepath.Join(env.audio, payload.AudioPath))
			if err != nil || !bytes.Equal(stored, body) {
				t.Fatalf("accepted job lost its audio: %q, err=%v", stored, err)
			}
			sources, err := filepath.Glob(filepath.Join(env.audio, "imports", "import:*"))
			if err != nil || len(sources) != 1 || sources[0] != filepath.Join(env.audio, payload.AudioPath) {
				t.Fatalf("final audio = %v, want only %s, err=%v", sources, payload.AudioPath, err)
			}
		})
	}
}

func TestImportRecoversInterruptedPublication(t *testing.T) {
	env := newTestEnv(t, nil)
	acceptedBytes := []byte("accepted before restart")
	accepted, err := env.importFile("accepted.wav", acceptedBytes)
	if err != nil {
		t.Fatal(err)
	}
	var payload ingestPayload
	if err := json.Unmarshal([]byte(env.job(accepted.JobID).PayloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	// A killed publisher can leave a complete final file while SQLite rolls
	// back its uncommitted recording and queue rows.
	interrupted := []byte("publisher killed before commit")
	orphan := filepath.Join(env.audio, "imports", "import:"+sha256Hex(interrupted)[:32]+".wav")
	if err := os.WriteFile(orphan, interrupted, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := env.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := memory.Open(env.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	restarted, err := New(Config{Store: store, DB: store.DB(), AudioDir: env.audio, Decoder: &fakeDecoder{},
		Transcription: asrprovider.FixtureTranscriber{}, ASRProvider: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Import(context.Background(), bytes.NewReader(interrupted), "retry.flac", int64(len(interrupted))); err != nil {
		t.Fatal(err)
	}
	sources, err := filepath.Glob(filepath.Join(env.audio, "imports", "import:*"))
	if err != nil || len(sources) != 2 {
		t.Fatalf("restart and retry left %v, want one source per accepted recording, err=%v", sources, err)
	}
	saved, err := os.ReadFile(filepath.Join(env.audio, payload.AudioPath))
	if err != nil || !bytes.Equal(saved, acceptedBytes) {
		t.Fatalf("previously accepted source = %q, err=%v", saved, err)
	}
}
