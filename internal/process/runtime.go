package process

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var ErrRetryConflict = errors.New("process: retry state conflict")

// RetryGuard checks a job's source inside the retry transaction, including on replay.
type RetryGuard func(context.Context, *sql.Tx, *Job) error

// RetryFailed requeues a failed or retry-wait job exactly once per requestID.
// expectedAttempt prevents a stale UI from retrying after another attempt ran.
func RetryFailed(ctx context.Context, db *sql.DB, id string, expectedAttempt int, requestID string, now time.Time, guard RetryGuard) (*Job, error) {
	if strings.TrimSpace(requestID) == "" {
		return nil, errors.New("process: request_id is required")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	job, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM processing_jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if guard != nil {
		if err := guard(ctx, tx, job); err != nil {
			return nil, err
		}
	}
	var prior string
	var priorAttempt int
	err = tx.QueryRowContext(ctx, `SELECT job_id,expected_attempt FROM processing_retry_requests WHERE request_id=?`, requestID).Scan(&prior, &priorAttempt)
	if err == nil {
		if prior != id || priorAttempt != expectedAttempt {
			return nil, ErrRetryConflict
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return job, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if job.AttemptCount != expectedAttempt {
		return nil, ErrRetryConflict
	}
	if job.Status != "failed" && job.Status != "retry_wait" {
		return nil, ErrRetryConflict
	}
	if strings.TrimSpace(job.InputSnapshotID) == "" {
		return nil, errors.New("process: job has no source snapshot")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO processing_retry_requests(request_id,job_id,expected_attempt,created_at) VALUES(?,?,?,?)`, requestID, id, expectedAttempt, ms(now)); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE processing_jobs SET status='queued',available_at=?,max_attempts=MAX(max_attempts,attempt_count+1),updated_at=? WHERE id=? AND attempt_count=? AND status IN ('failed','retry_wait')`, ms(now), ms(now), id, expectedAttempt)
	if err != nil {
		return nil, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected != 1 {
		return nil, ErrRetryConflict
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return Get(ctx, db, id)
}
