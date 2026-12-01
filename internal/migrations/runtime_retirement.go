package migrations

import (
	"context"
	"database/sql"
)

func applyRuntimeRetirement(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{"worker_heartbeats", "processing_retry_requests"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE EXISTS(SELECT 1 FROM profile_control WHERE id=1 AND retired=1)`); err != nil {
			return err
		}
	}
	for _, stmt := range retirementFenceStatements("worker_heartbeats", "processing_retry_requests") {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS memory_embeddings_provider ON memory_embeddings(provider_id,model_id,dims)`)
	return err
}
