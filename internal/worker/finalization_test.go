package worker

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"recordingmcp/internal/process"
)

func TestRunOnceReportsFinalizationFailure(t *testing.T) {
	for _, executionFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "fail"}[executionFails], func(t *testing.T) {
			db := openTestDB(t)
			enqueueJob(t, db, "finalization")
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			ran, err := RunOnce(context.Background(), Config{DB: db, WorkerID: "test", Executor: executorFunc(func(ctx context.Context, job process.Job) (string, error) {
				_, err := db.Exec(`CREATE TRIGGER reject_finalization BEFORE UPDATE ON processing_jobs BEGIN SELECT RAISE(ABORT,'synthetic finalization failure'); END`)
				if err != nil {
					t.Fatal(err)
				}
				if executionFails {
					return "", errors.New("synthetic execution failure")
				}
				return "result", nil
			})})
			if !ran || err == nil {
				t.Fatalf("ran=%v err=%v; finalization failure must reach caller", ran, err)
			}
			if !strings.Contains(logs.String(), "event=finalization_failed") || strings.Contains(logs.String(), "event=job_committed") {
				t.Fatalf("misleading logs: %s", &logs)
			}
			var status string
			if err := db.QueryRow(`SELECT status FROM processing_jobs`).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if status != "running" {
				t.Fatalf("uncommitted job status=%s", status)
			}
		})
	}
}
