package migrations

import "testing"

func TestMigration26AppliesAndFences(t *testing.T) {
	db := testDB(t)
	if err := Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE consolidation_requests`, `DROP TABLE consolidation_sources`, `DROP TABLE consolidations`,
		`ALTER TABLE worker_heartbeats DROP COLUMN consolidate_available`,
		`ALTER TABLE worker_heartbeats DROP COLUMN consolidate_enabled`,
		`DELETE FROM schema_migrations WHERE version>=26`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if got := mustVersion(t, t.Context(), db); got != len(migrations) {
		t.Fatalf("version=%d", got)
	}
	if _, err := db.Exec(`INSERT INTO worker_heartbeats(worker_id,pid,stages_json,generator_enabled,last_seen_at,consolidate_enabled,consolidate_available) VALUES('test',1,'[]',0,1,1,1)`); err != nil {
		t.Fatal(err)
	}
	inserts := []string{
		`INSERT INTO consolidations(id,request_json,created_at,updated_at) VALUES('c','{}',1,1)`,
		`INSERT INTO consolidation_sources(registration_id,kind,source_id,source_version) VALUES('c','turn','t','v1')`,
		`INSERT INTO consolidation_requests(registration_id,request_id,payload_sha256,job_id,status,created_at,updated_at) VALUES('c','request','hash','job','pending',1,1)`,
	}
	for _, q := range inserts {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO profile_control(id,retired,tombstone_id,created_at) VALUES(1,1,'retired',1)`); err != nil {
		t.Fatal(err)
	}
	for _, q := range append(inserts,
		`UPDATE consolidations SET version=2 WHERE id='c'`,
		`UPDATE consolidation_sources SET source_version='v2' WHERE registration_id='c'`,
		`UPDATE consolidation_requests SET status='failed' WHERE registration_id='c'`,
	) {
		if _, err := db.Exec(q); err == nil {
			t.Fatalf("retired write succeeded: %s", q)
		}
	}
}
