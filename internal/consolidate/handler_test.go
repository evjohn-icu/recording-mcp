package consolidate

import (
	"context"
	"errors"
	"testing"
	"time"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/process"
	"recordingmcp/internal/worker"
)

type callbackGenerator struct {
	run func(string, []string) ([]SummaryDraft, string, error)
}

func (g callbackGenerator) Summarize(_ context.Context, state string, ids []string) ([]SummaryDraft, string, error) {
	return g.run(state, ids)
}
func TestConsolidateGenerationNeverCommitsChangedSources(t *testing.T) {
	for _, change := range []string{"note_revision", "turn_text", "configuration", "deleted", "lost_lease"} {
		t.Run(change, func(t *testing.T) {
			s, req := fixture(t)
			r, err := Create(t.Context(), s.DB(), req, false, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = Enqueue(t.Context(), s.DB(), s, r.ID, "race", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			job, err := process.Claim(t.Context(), s.DB(), process.ClaimOptions{WorkerID: "test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			handler := &Handler{DB: s.DB(), Store: s, Model: "test"}
			handler.Generator = callbackGenerator{run: func(state string, ids []string) ([]SummaryDraft, string, error) {
				switch change {
				case "note_revision":
					_, err = s.DB().Exec(`UPDATE notes SET annotation_version='v2' WHERE id='na'`)
				case "turn_text":
					_, err = s.DB().Exec(`UPDATE turns SET content='changed synthetic evidence' WHERE id='ta'`)
				case "configuration":
					_, err = UpdateAutoMaintain(t.Context(), s.DB(), r.ID, true, r.Version, time.Now())
				case "deleted":
					err = Delete(t.Context(), s.DB(), r.ID, r.Version)
				case "lost_lease":
					_, err = s.DB().Exec(`UPDATE processing_jobs SET lease_expires_at=0 WHERE id=?`, job.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
				return Synthetic{}.Summarize(t.Context(), state, ids)
			}}
			_, err = handler.Execute(t.Context(), *job)
			if change == "lost_lease" || change == "deleted" {
				if err == nil || errors.Is(err, worker.ErrFinalized) {
					t.Fatalf("lost lease committed: %v", err)
				}
			} else if !errors.Is(err, worker.ErrFinalized) {
				t.Fatal(err)
			}
			var bodies int
			if e := s.DB().QueryRow(`SELECT count(*) FROM consolidations WHERE result_json<>''`).Scan(&bodies); e != nil || bodies != 0 {
				t.Fatalf("stale generation persisted: %d %v", bodies, e)
			}
		})
	}
}
func TestConsolidateDropsBadSummaryReferences(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := contextbrief.BuildSnapshot(t.Context(), tx, req)
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	entries := contextbrief.Entries(snap.Result)
	var a, b string
	for _, e := range entries {
		if evidenceConversation(snap, e.ID) == "a" {
			a = e.ID
		}
		if evidenceConversation(snap, e.ID) == "b" {
			b = e.ID
		}
	}
	execute(t, s, r.ID, "invalid", callbackGenerator{run: func(string, []string) ([]SummaryDraft, string, error) {
		return []SummaryDraft{
			{Text: "valid synthesis", EvidenceEntryIDs: []string{a, b}},
			{Text: "invented", EvidenceEntryIDs: []string{a, "invented"}},
			{Text: "single conversation", EvidenceEntryIDs: []string{a, a}},
			{Text: "", EvidenceEntryIDs: []string{a, b}},
		}, "test", nil
	}})
	v, err := Current(t.Context(), s, s.DB(), r.ID, time.Now())
	if err != nil || v.Result == nil || len(v.Result.Summaries) != 1 || v.Result.DroppedInvalid != 3 {
		t.Fatalf("view=%+v err=%v", v, err)
	}
}
func TestConsolidateAutoScanAdvancesFairly(t *testing.T) {
	s, req := fixture(t)
	for i := 1; i <= 12; i++ {
		req.MaxItems = 20 + i
		if _, err := Create(t.Context(), s.DB(), req, true, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	first, err := ScanAuto(t.Context(), s.DB(), s, now, 10)
	if err != nil || len(first) != 10 {
		t.Fatalf("first=%d %v", len(first), err)
	}
	next, err := ScanAuto(t.Context(), s.DB(), s, now.Add(time.Minute), 10)
	if err != nil || len(next) != 2 {
		t.Fatalf("next=%d %v", len(next), err)
	}
	again, err := ScanAuto(t.Context(), s.DB(), s, now.Add(2*time.Minute), 20)
	if err != nil || len(again) != 0 {
		t.Fatalf("duplicate automatic jobs: %v %v", again, err)
	}
}
func TestConsolidateRetirementPurgesAndFencesNewWrites(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	execute(t, s, r.ID, "retire", Synthetic{})
	if err = s.BeginProfileRetirement(t.Context(), "test-retirement"); err != nil {
		t.Fatal(err)
	}
	if _, err = Current(t.Context(), s, s.DB(), r.ID, time.Now()); err == nil {
		t.Fatal("retired source exposed result")
	}
	if err = s.PurgeRetiredProfile(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"consolidations", "consolidation_sources", "consolidation_requests"} {
		var n int
		if err = s.DB().QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s=%d %v", table, n, err)
		}
	}
	if _, err = Create(t.Context(), s.DB(), req, false, time.Now()); err == nil {
		t.Fatal("retired profile accepted registration")
	}
}
