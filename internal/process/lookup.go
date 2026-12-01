package process

import (
	"context"
	"database/sql"
)

// GetByIdempotencyKey returns the durable request or sql.ErrNoRows.
func GetByIdempotencyKey(ctx context.Context, db *sql.DB, key string) (*Job, error) {
	return scanJob(db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM processing_jobs WHERE idempotency_key=?`, key))
}

// GetResultRef reads the latest attempt's result reference, including NULL
// for an attempt that has not recorded a result.
func GetResultRef(ctx context.Context, db *sql.DB, jobID string) (sql.NullString, error) {
	var ref sql.NullString
	err := db.QueryRowContext(ctx, `SELECT result_ref FROM processing_attempts WHERE job_id=? ORDER BY attempt DESC LIMIT 1`, jobID).Scan(&ref)
	return ref, err
}
