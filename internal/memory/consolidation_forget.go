package memory

import (
	"context"
	"database/sql"
	"time"
)

// Preview digests include stored results whose manifests touch the conversation.
// Invalidation itself uses exact source IDs, so forgetting one turn cannot
// erase a result supported only by other turns from the same conversation.
const consolidationConversationScope = `EXISTS(SELECT 1 FROM consolidation_sources cs WHERE cs.registration_id=c.id AND cs.conversation_id=?)`

func invalidateConsolidationsForSources(ctx context.Context, tx *sql.Tx, turnIDs, noteIDs []string, now time.Time) ([]string, error) {
	args := append(stringsToAny(turnIDs), stringsToAny(noteIDs)...)
	ids, err := idsFromQuery(ctx, tx, `SELECT DISTINCT registration_id FROM consolidation_sources WHERE (kind='turn' AND source_id IN (`+placeholdersOrFalse(turnIDs)+`)) OR (kind='note' AND source_id IN (`+placeholdersOrFalse(noteIDs)+`)) ORDER BY registration_id`, args...)
	if err != nil {
		return nil, err
	}
	jobs := []string{}
	for _, id := range ids {
		affected, err := idsFromQuery(ctx, tx, `SELECT job_id FROM consolidation_requests WHERE registration_id=? ORDER BY job_id`, id)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, affected...)
		if _, err = tx.ExecContext(ctx, `DELETE FROM consolidation_sources WHERE registration_id=?`, id); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE consolidation_requests SET status=CASE WHEN status='pending' THEN 'cancelled' ELSE status END,payload_sha256='',updated_at=? WHERE registration_id=?`, now.UnixMilli(), id); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE consolidations SET result_json='',result_snapshot_id='',result_fingerprint='',model='',last_enqueued_fingerprint='',last_job_id='',version=version+1,updated_at=? WHERE id=?`, now.UnixMilli(), id); err != nil {
			return nil, err
		}
	}
	jobs = uniqueStrings(jobs)
	if len(jobs) > 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE processing_attempts SET outcome='cancelled',finished_at=? WHERE outcome='running' AND job_id IN (`+placeholdersOrFalse(jobs)+`)`, append([]any{now.UnixMilli()}, stringsToAny(jobs)...)...); err != nil {
			return nil, err
		}
	}
	return jobs, nil
}
