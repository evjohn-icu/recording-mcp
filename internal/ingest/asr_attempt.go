package ingest

import (
	"context"
	"database/sql"
	"errors"

	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/process"
)

// The persisted payload binds the lease to the recording being projected.
// Each write checks the live job, including renewals since Claim returned.
const activeASRAttempt = `SELECT 1 FROM processing_jobs WHERE id=? AND stage='` + jobproto.StageASR + `' AND status='running' AND lease_token=? AND attempt_count=? AND payload_json=? AND lease_expires_at>?`

type asrAttempt struct {
	service     *Service
	job         *process.Job
	recordingID string
}

func (a asrAttempt) check(ctx context.Context, q rowQuerier) error {
	var active int
	err := q.QueryRowContext(ctx, activeASRAttempt, a.job.ID, a.job.LeaseToken, a.job.AttemptCount, a.job.PayloadJSON, a.service.now().UnixMilli()).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return process.ErrLeaseLost
	}
	return err
}

func (a asrAttempt) ingest(ctx context.Context, result asrinput.Result) error {
	_, err := a.service.store.IngestASRJobTranscript(ctx, result, func(tx *sql.Tx) error { return a.check(ctx, tx) })
	return err
}

func (a asrAttempt) update(ctx context.Context, fields string, values ...any) error {
	now := a.service.now().UnixMilli()
	values = append(values, now, a.recordingID, a.job.ID, a.job.LeaseToken, a.job.AttemptCount, a.job.PayloadJSON, now)
	res, err := a.service.db.ExecContext(ctx, `UPDATE sync_recordings SET `+fields+`, updated_at=? WHERE recording_id=? AND EXISTS (`+activeASRAttempt+`)`, values...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return process.ErrLeaseLost
	}
	return err
}
