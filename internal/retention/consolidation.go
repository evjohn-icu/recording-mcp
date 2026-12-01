// Consolidation persistence owner. Every retention operation on the
// consolidations, consolidation_sources and consolidation_requests tables —
// source-driven invalidation, deregistration job lookup, retired profile
// purge and the forget preview digest — is defined here and only here.
// memory and consolidate call into these functions inside their own
// transactions; this file must never import memory.
package retention

import (
	"context"
	"database/sql"
	"time"
)

// consolidationConversationScope matches registrations whose stored manifest
// contains the conversation. Digest previews include stored results whose
// manifests touch the conversation; the invalidation itself uses exact source
// IDs so forgetting one turn cannot erase a result supported only by other
// turns from the same conversation.
const consolidationConversationScope = `EXISTS(SELECT 1 FROM consolidation_sources cs WHERE cs.registration_id=c.id AND cs.conversation_id=?)`

// InvalidateConsolidationsForSourcesTx hides every consolidation whose stored
// manifest touches the forgotten sources. It cancels pending requests, clears
// the derived result bodies so the read side hides the old text, and cancels
// the running attempts of the affected consolidation jobs. It returns the
// affected job IDs so the caller can scrub the queue rows in the same
// transaction; forgetting must stay synchronous.
func InvalidateConsolidationsForSourcesTx(ctx context.Context, tx *sql.Tx, turnIDs, noteIDs []string, now time.Time) ([]string, error) {
	args := append(stringsToAny(turnIDs), stringsToAny(noteIDs)...)
	ids, err := idsFromQuery(ctx, tx, `SELECT DISTINCT registration_id FROM consolidation_sources WHERE (kind='turn' AND source_id IN (`+placeholdersOrFalse(turnIDs)+`)) OR (kind='note' AND source_id IN (`+placeholdersOrFalse(noteIDs)+`)) ORDER BY registration_id`, args...)
	if err != nil {
		return nil, err
	}
	jobs := []string{}
	for _, id := range ids {
		affected, err := ConsolidationJobIDsTx(ctx, tx, id)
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

// ConsolidationJobIDsTx lists the queue jobs registered for one registration,
// ordered for stable cancellation and scrubbing.
func ConsolidationJobIDsTx(ctx context.Context, tx *sql.Tx, registrationID string) ([]string, error) {
	return idsFromQuery(ctx, tx, `SELECT job_id FROM consolidation_requests WHERE registration_id=? ORDER BY job_id`, registrationID)
}

// PurgeRetiredConsolidationsTx deletes every consolidation row of a retired
// profile: manifests, requests and registrations themselves.
func PurgeRetiredConsolidationsTx(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{"consolidation_sources", "consolidation_requests", "consolidations"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return tablePurgeError(table, err)
		}
	}
	return nil
}

// ConsolidationDigestQueries returns the consolidation rows hashed into the
// forget preview state guard, in stable hash order. Every query takes the
// affected conversation ID as its only bound argument.
func ConsolidationDigestQueries() []DigestQuery {
	return []DigestQuery{
		{"consolidations", `SELECT c.id,c.request_json,c.version,c.auto_maintain,c.result_snapshot_id,c.result_json,c.result_fingerprint,c.model,c.last_enqueued_fingerprint,c.last_job_id FROM consolidations c WHERE ` + consolidationConversationScope + ` ORDER BY c.id`},
		{"consolidation_sources", `SELECT cs.* FROM consolidation_sources cs JOIN consolidations c ON c.id=cs.registration_id WHERE ` + consolidationConversationScope + ` ORDER BY cs.registration_id,cs.kind,cs.source_id`},
		{"consolidation_requests", `SELECT cr.* FROM consolidation_requests cr JOIN consolidations c ON c.id=cr.registration_id WHERE ` + consolidationConversationScope + ` ORDER BY cr.registration_id,cr.request_id`},
		{"consolidation_jobs", `SELECT j.id,j.payload_json FROM processing_jobs j JOIN consolidation_requests cr ON cr.job_id=j.id JOIN consolidations c ON c.id=cr.registration_id WHERE ` + consolidationConversationScope + ` ORDER BY j.id`},
		{"consolidation_attempts", `SELECT a.id,a.error_json,a.result_ref,a.usage_json FROM processing_attempts a JOIN consolidation_requests cr ON cr.job_id=a.job_id JOIN consolidations c ON c.id=cr.registration_id WHERE ` + consolidationConversationScope + ` ORDER BY a.id`},
	}
}
