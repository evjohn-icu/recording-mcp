package ingest

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/asrprovider"
	"recordingmcp/internal/process"
)

type interruptedWholeFile struct {
	takeover func()
	err      error
	result   bool
}

func (s interruptedWholeFile) Transcribe(_ context.Context, _ string, meta asrprovider.MetaBasis) ([]asrinput.Result, error) {
	s.takeover()
	if s.result {
		return []asrinput.Result{stubWindowResult(asrprovider.Window{Index: 1, EndMS: 5000}, meta)}, nil
	}
	return nil, s.err
}

type interruptedChunk struct {
	interruptedWholeFile
	emit bool
}

func (s interruptedChunk) WindowPlan() (int64, int64) { return 5000, 0 }

func (s interruptedChunk) TranscribeChunks(_ context.Context, _ string, meta asrprovider.MetaBasis, _ []int, emit func(asrinput.Result) error) error {
	s.takeover()
	if s.emit {
		return emit(stubWindowResult(asrprovider.Window{Index: 1, EndMS: 5000}, meta))
	}
	return s.err
}

type recordingProjection struct {
	state, transcription string
	total, done, failed  int
	coverage, updated    int64
	lastError            sql.NullString
}

func projection(t *testing.T, env *testEnv, id string) recordingProjection {
	t.Helper()
	var p recordingProjection
	err := env.store.DB().QueryRow(`SELECT state, transcription_state, total_chunks, completed_chunks, failed_chunks, coverage_ms, updated_at, last_error FROM sync_recordings WHERE recording_id=?`, id).
		Scan(&p.state, &p.transcription, &p.total, &p.done, &p.failed, &p.coverage, &p.updated, &p.lastError)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunASRJobFencesDisplacedAttempt(t *testing.T) {
	for _, mode := range []string{"chunk-callback", "chunk-result", "chunk-failure", "chunk-completion", "chunk-cancel", "whole-result", "whole-failure", "whole-completion", "whole-cancel"} {
		t.Run(mode, func(t *testing.T) {
			env, queued, res := queuedChunkEnv(t, &stubChunkTranscriber{windowMS: 5000})
			now := time.Now()
			claim := func(worker string, at time.Time) process.Job {
				t.Helper()
				job, err := process.Claim(context.Background(), env.store.DB(), process.ClaimOptions{
					WorkerID: worker, Stages: []string{"asr"}, Lease: time.Minute, Now: at,
				})
				if err != nil || job == nil || job.ID != queued.ID {
					t.Fatalf("claim %s: job=%v err=%v", worker, job, err)
				}
				return *job
			}
			old := claim("old", now)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var want recordingProjection
			transcriptRows := func() [3]int {
				return [3]int{
					env.count(`SELECT count(*) FROM source_attachments`),
					env.count(`SELECT count(*) FROM turns`),
					env.count(`SELECT count(*) FROM processing_jobs`),
				}
			}
			var wantRows [3]int
			var tookOver bool
			displaced := *env.svc
			displaced.now = func() time.Time { return now }
			interruption := interruptedWholeFile{takeover: func() {
				now = now.Add(2 * time.Minute)
				winner := claim("winner", now)
				env.svc.now = func() time.Time { return now }
				if mode != "chunk-completion" && mode != "whole-completion" && mode != "chunk-result" && mode != "whole-result" {
					ref, err := env.svc.RunASRJob(context.Background(), winner)
					if err != nil {
						t.Fatal(err)
					}
					if err := process.Complete(context.Background(), env.store.DB(), winner.ID, winner.LeaseToken, ref, now); err != nil {
						t.Fatal(err)
					}
				}
				want = projection(t, env, providerRecordingID(res))
				wantRows = transcriptRows()
				tookOver = true
				now = now.Add(time.Second)
				if mode == "chunk-cancel" || mode == "whole-cancel" {
					cancel()
				}
			}}
			switch mode {
			case "whole-result":
				interruption.result = true
			case "chunk-failure", "whole-failure":
				interruption.err = &asrprovider.RunnerError{Code: "asr_timeout", Message: "synthetic lease race", Index: 1}
			case "chunk-cancel", "whole-cancel":
				interruption.err = context.Canceled
			}
			if mode[:5] == "chunk" {
				displaced.trans = interruptedChunk{interruptedWholeFile: interruption, emit: mode == "chunk-callback" || mode == "chunk-result"}
			} else {
				displaced.trans = interruption
			}
			_, err := displaced.RunASRJob(ctx, old)
			if !tookOver {
				t.Fatal("first attempt did not enter inference")
			}
			if got := projection(t, env, providerRecordingID(res)); got != want {
				t.Errorf("displaced attempt changed projection: got %+v, want %+v", got, want)
			}
			if got := transcriptRows(); got != wantRows {
				t.Errorf("displaced attempt changed attachments/turns/jobs: got %v, want %v", got, wantRows)
			}
			if !errors.Is(err, process.ErrLeaseLost) && !(ctx.Err() != nil && errors.Is(err, context.Canceled)) {
				t.Errorf("displaced handler returned %v", err)
			}
		})
	}
}

func TestRunASRJobRejectsUnclaimedAndCompletedLeases(t *testing.T) {
	env, queued, res := queuedChunkEnv(t, &stubChunkTranscriber{windowMS: 5000})
	ctx := context.Background()
	checkRejected := func(job process.Job) {
		t.Helper()
		before := projection(t, env, providerRecordingID(res))
		_, err := env.svc.RunASRJob(ctx, job)
		if !errors.Is(err, process.ErrLeaseLost) {
			t.Errorf("%s job with attempt %d returned %v", job.Status, job.AttemptCount, err)
		}
		if after := projection(t, env, providerRecordingID(res)); after != before {
			t.Errorf("%s job changed progress from %+v to %+v", job.Status, before, after)
		}
	}
	checkRejected(queued)
	now := time.Now()
	job, err := process.Claim(ctx, env.store.DB(), process.ClaimOptions{WorkerID: "owner", Stages: []string{"asr"}, Lease: time.Minute, Now: now})
	if err != nil || job == nil {
		t.Fatalf("claim = %v, err=%v", job, err)
	}
	wrongAttempt := *job
	wrongAttempt.AttemptCount++
	checkRejected(wrongAttempt)
	ref, err := env.svc.RunASRJob(ctx, *job)
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Complete(ctx, env.store.DB(), job.ID, job.LeaseToken, ref, now); err != nil {
		t.Fatal(err)
	}
	env.svc.now = func() time.Time { return now.Add(time.Second) }
	checkRejected(*job)
}
