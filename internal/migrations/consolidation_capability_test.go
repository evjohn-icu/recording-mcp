package migrations

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
)

// A fresh driver has no application functions. It models a pre-v26 binary
// even though the test process also owns a capability-aware default driver.
func init() { sql.Register("sqlite-consolidation-legacy-test", &sqlite.Driver{}) }
func TestConsolidationCleanupRequiresProcessCapability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capability.db")
	current, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if err = Apply(context.Background(), current); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO profile_control(id,retired,tombstone_id,created_at) VALUES(1,0,'',1)`,
		`INSERT INTO forget_tombstones(id,scope,requested_id,locator_key,expected_state_hash,status,created_at) VALUES('existing','conversation','synthetic','locator','hash','pending_external_cleanup',1)`,
		`INSERT INTO consolidations(id,request_json,result_json,created_at,updated_at) VALUES('derived','{}','{"summaries":[{"text":"synthetic derived copy"}]}',1,1)`,
	} {
		if _, err = current.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	legacy, err := sql.Open("sqlite-consolidation-legacy-test", path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	cases := []struct{ name, query string }{
		{"commit_forget", `INSERT INTO forget_tombstones(id,scope,requested_id,locator_key,expected_state_hash,status,created_at) VALUES('new','conversation','other','new-locator','hash','pending_external_cleanup',1)`},
		{"resume_forget", `UPDATE forget_tombstones SET affected_recordings_json='[]' WHERE id='existing'`},
		{"complete_forget", `UPDATE forget_tombstones SET status='complete' WHERE id='existing'`},
		{"begin_retirement", `UPDATE profile_control SET retired=1,tombstone_id='retire' WHERE id=1`},
		{"insert_retirement", `INSERT OR IGNORE INTO profile_control(id,retired,tombstone_id,created_at) VALUES(1,1,'retire',1)`},
		{"purge_retirement", `DELETE FROM forget_tombstones`},
		{"purge_with_no_tombstones", `DELETE FROM forget_tombstones WHERE id='absent'`},
		{"suppress_note", `INSERT INTO ai_note_suppressions(recording_id,source_segment_id,kind,created_at) VALUES('r','s','suggestion',1)`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := legacy.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			// The old purge can remove earlier tables before reaching its tombstone
			// deletion. A failure must roll the whole transaction back.
			if _, err = tx.Exec(`DELETE FROM consolidations WHERE id='derived'`); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(tc.query); err == nil || !strings.Contains(err.Error(), "recordingmcp_consolidation_cleanup_v26") {
				t.Fatalf("legacy write did not fail closed: %v", err)
			}
			if err = tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			var n int
			if err = current.QueryRow(`SELECT count(*) FROM consolidations WHERE id='derived'`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("failed old purge committed partial deletion: %d %v", n, err)
			}
		})
	}
	if _, err = current.Exec(`UPDATE forget_tombstones SET affected_recordings_json='[]',redaction_done=1 WHERE id='existing'`); err != nil {
		t.Fatalf("new process cannot resume: %v", err)
	}
	if _, err = current.Exec(`UPDATE profile_control SET retired=1,tombstone_id='retire' WHERE id=1`); err != nil {
		t.Fatalf("new process cannot retire: %v", err)
	}
	if _, err = current.Exec(`DELETE FROM forget_tombstones`); err != nil {
		t.Fatalf("new process cannot purge: %v", err)
	}
}
