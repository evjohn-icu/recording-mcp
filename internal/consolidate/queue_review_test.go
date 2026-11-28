package consolidate

import (
	"errors"
	"recordingmcp/internal/process"
	"recordingmcp/internal/worker"
	"testing"
	"time"
)

func TestEquivalentRequestsPersistAliases(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := Enqueue(t.Context(), s.DB(), s, r.ID, "a", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b, inserted, err := Enqueue(t.Context(), s.DB(), s, r.ID, "b", time.Now())
	if err != nil || inserted || a != b {
		t.Fatalf("alias=%s inserted=%v err=%v", b, inserted, err)
	}
	b2, _, err := Enqueue(t.Context(), s.DB(), s, r.ID, "b", time.Now())
	if err != nil || b2 != a {
		t.Fatalf("alias replay=%s %v", b2, err)
	}
	job, err := process.Claim(t.Context(), s.DB(), process.ClaimOptions{WorkerID: "test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&Handler{DB: s.DB(), Store: s, Generator: Synthetic{}}).Execute(t.Context(), *job)
	if !errors.Is(err, worker.ErrFinalized) {
		t.Fatal(err)
	}
	var completed int
	if err = s.DB().QueryRow(`SELECT count(*) FROM consolidation_requests WHERE registration_id=? AND status='complete'`, r.ID).Scan(&completed); err != nil || completed != 2 {
		t.Fatalf("aliases incomplete: %d %v", completed, err)
	}
}
func TestDifferentSnapshotsNeverShareActiveJob(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := Enqueue(t.Context(), s.DB(), s, r.ID, "first", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`UPDATE turns SET content='new synthetic body' WHERE id='ta'`); err != nil {
		t.Fatal(err)
	}
	second, inserted, err := Enqueue(t.Context(), s.DB(), s, r.ID, "second", time.Now())
	if err != nil || !inserted || second == first {
		t.Fatalf("changed snapshot shared old job: %s %v %v", second, inserted, err)
	}
}
func TestAutoReschedulesCancelledVersionWithSameSources(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := ScanAuto(t.Context(), s.DB(), s, time.Now(), 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("initial=%v %v", jobs, err)
	}
	if _, err = UpdateAutoMaintain(t.Context(), s.DB(), r.ID, true, r.Version, time.Now()); err != nil {
		t.Fatal(err)
	}
	job, err := process.Claim(t.Context(), s.DB(), process.ClaimOptions{WorkerID: "test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&Handler{DB: s.DB(), Store: s, Generator: Synthetic{}}).Execute(t.Context(), *job)
	if !errors.Is(err, worker.ErrFinalized) {
		t.Fatal(err)
	}
	next, err := ScanAuto(t.Context(), s.DB(), s, time.Now().Add(time.Minute), 10)
	if err != nil || len(next) != 1 || next[0] == jobs[0] {
		t.Fatalf("cancelled version stuck: %v %v", next, err)
	}
}
func TestDeleteRecreateNeverReusesQueueIdentity(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := Enqueue(t.Context(), s.DB(), s, r.ID, "same", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = Delete(t.Context(), s.DB(), r.ID, r.Version); err != nil {
		t.Fatal(err)
	}
	r, err = Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	second, inserted, err := Enqueue(t.Context(), s.DB(), s, r.ID, "same", time.Now())
	if err != nil || !inserted || first == second {
		t.Fatalf("recreated registration reused old job: %s %v %v", second, inserted, err)
	}
	job, err := process.Get(t.Context(), s.DB(), second)
	if err != nil || job.Status != "queued" {
		t.Fatalf("new job=%+v %v", job, err)
	}
}
func TestDeleteScrubsCompletedAttempts(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	execute(t, s, r.ID, "private-request", Synthetic{})
	var job string
	if err = s.DB().QueryRow(`SELECT last_job_id FROM consolidations WHERE id=?`, r.ID).Scan(&job); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`UPDATE processing_attempts SET error_json='sensitive error',usage_json='sensitive usage' WHERE job_id=?`, job); err != nil {
		t.Fatal(err)
	}
	if err = Delete(t.Context(), s.DB(), r.ID, 2); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.DB().QueryRow(`SELECT count(*) FROM processing_attempts WHERE job_id=? AND (error_json IS NOT NULL OR result_ref IS NOT NULL OR usage_json IS NOT NULL)`, job).Scan(&n); err != nil || n != 0 {
		t.Fatalf("attempt payload retained=%d %v", n, err)
	}
	persisted, err := process.Get(t.Context(), s.DB(), job)
	if err != nil || persisted.PayloadJSON != "{}" {
		t.Fatalf("job payload retained=%+v %v", persisted, err)
	}
}
