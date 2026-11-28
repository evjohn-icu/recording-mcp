package consolidate

import (
	"testing"
	"time"

	"recordingmcp/internal/contextbrief"
)

func TestAutoEnqueueRechecksScanSelection(t *testing.T) {
	for _, change := range []string{"disabled", "disabled_then_reenabled", "sources_changed"} {
		t.Run(change, func(t *testing.T) {
			s, req := fixture(t)
			selected, err := Create(t.Context(), s.DB(), req, true, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			tx, err := s.DB().BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := contextbrief.BuildSnapshot(t.Context(), tx, selected.Request)
			tx.Rollback()
			if err != nil {
				t.Fatal(err)
			}
			// Deterministically interleave the user's write after the scanner has
			// selected its registration and snapshot, before its enqueue transaction.
			switch change {
			case "disabled", "disabled_then_reenabled":
				updated, e := UpdateAutoMaintain(t.Context(), s.DB(), selected.ID, false, selected.Version, time.Now())
				if e != nil {
					t.Fatal(e)
				}
				if change == "disabled_then_reenabled" {
					if _, e = UpdateAutoMaintain(t.Context(), s.DB(), selected.ID, true, updated.Version, time.Now()); e != nil {
						t.Fatal(e)
					}
				}
			case "sources_changed":
				if _, err = s.DB().Exec(`UPDATE turns SET content='new synthetic source' WHERE id='ta'`); err != nil {
					t.Fatal(err)
				}
			}
			job, inserted, err := enqueueAuto(t.Context(), s.DB(), s, selected, snapshot, time.Now())
			if err != nil || inserted || job != "" {
				t.Fatalf("outdated scan enqueued: job=%s inserted=%v error=%v", job, inserted, err)
			}
			for _, table := range []string{"processing_jobs", "consolidation_requests"} {
				var count int
				if err = s.DB().QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
					t.Fatalf("%s has enqueue side effects: %d %v", table, count, err)
				}
			}
			current, err := Get(t.Context(), s.DB(), selected.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.LastJobID != "" || current.LastEnqueuedFingerprint != "" {
				t.Fatalf("skipped scan changed bookkeeping: %+v", current)
			}
			if change == "disabled" {
				// Disabling background maintenance does not revoke an explicit manual
				// generation request using its own consent path.
				job, inserted, err = Enqueue(t.Context(), s.DB(), s, selected.ID, "manual-after-disable", time.Now())
				if err != nil || !inserted || job == "" {
					t.Fatalf("manual request blocked: %s %v %v", job, inserted, err)
				}
			}
		})
	}
}
