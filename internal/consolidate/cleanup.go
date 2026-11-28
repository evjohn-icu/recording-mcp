package consolidate

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

func scrubDeletedJobs(ctx context.Context, tx *sql.Tx, jobIDs []string, now time.Time) error {
	if len(jobIDs) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(jobIDs)), ",")
	jobArgs := make([]any, 0, len(jobIDs))
	for _, id := range jobIDs {
		jobArgs = append(jobArgs, id)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM processing_retry_requests WHERE job_id IN (`+placeholders+`)`, jobArgs...); err != nil {
		return err
	}
	updateArgs := append([]any{now.UnixMilli()}, jobArgs...)
	if _, err := tx.ExecContext(ctx, `UPDATE processing_jobs SET payload_json='{}',lease_token=NULL,lease_expires_at=NULL,worker_id=NULL, status=CASE WHEN status IN ('queued','running','retry_wait') THEN 'cancelled' ELSE status END,updated_at=? WHERE id IN (`+placeholders+`)`, updateArgs...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE processing_attempts SET error_json=NULL,result_ref=NULL,usage_json=NULL,finished_at=CASE WHEN outcome='running' THEN ? ELSE finished_at END,outcome=CASE WHEN outcome='running' THEN 'cancelled' ELSE outcome END WHERE job_id IN (`+placeholders+`)`, updateArgs...); err != nil {
		return err
	}
	return nil
}

func consolidationJobIDs(ctx context.Context, tx *sql.Tx, registrationID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT job_id FROM consolidation_requests WHERE registration_id=? ORDER BY job_id`, registrationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
