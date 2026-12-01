package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/process"
)

var ErrStaleSource = errors.New("process: source snapshot is stale")

// RetryFailedForConversation verifies that the job still belongs to the current
// source in the same transaction that records the retry request and requeues it.
func (s *Store) RetryFailedForConversation(ctx context.Context, conversationID, jobID string, expectedAttempt int, requestID string, now time.Time) (*process.Job, error) {
	guard := func(ctx context.Context, tx *sql.Tx, job *process.Job) error {
		var payload struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
			return err
		}
		if payload.ConversationID != "" && payload.ConversationID != conversationID {
			return ErrStaleSource
		}
		if job.Stage == jobproto.StageExtract {
			var active bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM source_attachments WHERE id=? AND conversation_id=? AND active=1)`, job.InputSnapshotID, conversationID).Scan(&active); err != nil {
				return err
			}
			if !active {
				return ErrStaleSource
			}
		} else if job.InputSnapshotID != conversationID || payload.ConversationID != conversationID {
			return ErrStaleSource
		}
		var present bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id=? AND recording_id IS NOT NULL)`, conversationID).Scan(&present); err != nil {
			return err
		}
		if !present {
			return ErrStaleSource
		}
		return nil
	}
	return process.RetryFailed(ctx, s.db, jobID, expectedAttempt, requestID, now, guard)
}
