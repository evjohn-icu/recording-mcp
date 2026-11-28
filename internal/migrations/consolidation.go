package migrations

import (
	"context"
	"database/sql"
)

func applyConsolidationSchema(ctx context.Context, tx *sql.Tx) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS consolidations(id TEXT PRIMARY KEY,request_json TEXT NOT NULL,version INTEGER NOT NULL DEFAULT 1,auto_maintain INTEGER NOT NULL DEFAULT 0 CHECK(auto_maintain IN (0,1)),result_snapshot_id TEXT NOT NULL DEFAULT '',result_json TEXT NOT NULL DEFAULT '',result_fingerprint TEXT NOT NULL DEFAULT '',model TEXT NOT NULL DEFAULT '',last_enqueued_fingerprint TEXT NOT NULL DEFAULT '',last_job_id TEXT NOT NULL DEFAULT '',auto_checked_at INTEGER NOT NULL DEFAULT 0,created_at INTEGER NOT NULL,updated_at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS consolidations_auto ON consolidations(auto_maintain,auto_checked_at)`,
		`CREATE TABLE IF NOT EXISTS consolidation_sources(registration_id TEXT NOT NULL REFERENCES consolidations(id),kind TEXT NOT NULL CHECK(kind IN ('turn','note','highlight','link')),source_id TEXT NOT NULL,source_version TEXT NOT NULL DEFAULT '',conversation_id TEXT NOT NULL DEFAULT '',PRIMARY KEY(registration_id,kind,source_id))`,
		`CREATE INDEX IF NOT EXISTS consolidation_sources_source ON consolidation_sources(kind,source_id)`,
		`CREATE INDEX IF NOT EXISTS consolidation_sources_conversation ON consolidation_sources(conversation_id)`,
		`CREATE TABLE IF NOT EXISTS consolidation_requests(registration_id TEXT NOT NULL REFERENCES consolidations(id),request_id TEXT NOT NULL,payload_sha256 TEXT NOT NULL,job_id TEXT NOT NULL,status TEXT NOT NULL CHECK(status IN ('pending','complete','failed','cancelled','conflict')),created_at INTEGER NOT NULL,updated_at INTEGER NOT NULL,PRIMARY KEY(registration_id,request_id))`,
		`CREATE INDEX IF NOT EXISTS consolidation_requests_job ON consolidation_requests(job_id)`,
	}
	statements = append(statements, retirementFenceStatements("consolidations", "consolidation_sources", "consolidation_requests")...)
	statements = append(statements, consolidationCleanupFenceStatements()...)
	for _, q := range statements {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	for _, column := range []string{"consolidate_enabled", "consolidate_available"} {
		if err := addColumnIfMissing(ctx, tx, "worker_heartbeats", column, `ALTER TABLE worker_heartbeats ADD COLUMN `+column+` INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}
