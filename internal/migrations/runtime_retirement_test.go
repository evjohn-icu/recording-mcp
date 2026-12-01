package migrations

import (
	"strings"
	"testing"
)

func TestRuntimeRetirementUpgradeFromV27(t *testing.T) {
	const heartbeat = `INSERT INTO worker_heartbeats(worker_id,pid,stages_json,generator_enabled,last_seen_at) VALUES('w',1,'[]',0,1)`
	const retry = `INSERT INTO processing_retry_requests(request_id,job_id,expected_attempt,created_at) VALUES('r','job',0,1)`
	const retire = `INSERT INTO profile_control(id,retired) VALUES(1,1)`
	for _, retired := range []bool{false, true} {
		name := "active"
		if retired {
			name = "already-retired"
		}
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			ctx := t.Context()
			applyUpTo(t, ctx, db, 27)
			exec := func(q string) {
				t.Helper()
				if _, err := db.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO processing_jobs(id,stage,input_snapshot_id,idempotency_key,status,available_at,created_at,updated_at) VALUES('job','extract','input','key','queued',1,1,1)`)
			if retired {
				exec(retire)
			}
			exec(heartbeat)
			exec(retry)
			if err := Apply(ctx, db); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"worker_heartbeats", "processing_retry_requests"} {
				want := 1
				if retired {
					want = 0
				}
				var count int
				if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil || count != want {
					t.Fatalf("%s after upgrade: count = %d, want %d, err = %v", table, count, want, err)
				}
			}
			if !retired {
				exec(retire)
				for _, q := range []string{`UPDATE worker_heartbeats SET pid=2`, `UPDATE processing_retry_requests SET expected_attempt=2`} {
					if _, err := db.ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), "profile is permanently retired") {
						t.Fatalf("%s: %v", q, err)
					}
				}
				exec(`DELETE FROM worker_heartbeats`)
				exec(`DELETE FROM processing_retry_requests`)
			}
			for _, q := range []string{heartbeat, retry} {
				if _, err := db.ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), "profile is permanently retired") {
					t.Fatalf("%s: %v", q, err)
				}
			}
		})
	}
}
