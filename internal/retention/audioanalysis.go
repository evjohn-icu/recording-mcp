// Audio-analysis persistence owner. Every retention operation on the
// audio-analysis tables — speaker-mapping invalidation, forget purge, retired
// profile purge and the forget preview digest — is defined here and only
// here. memory, ingestion and the analysis store call into these functions
// inside their own transactions; this file must never import memory.
package retention

import (
	"context"
	"database/sql"
	"time"
)

// InvalidateSpeakerMappingTx invalidates every speaker-mapping run pinned to
// the superseded attachment and clears its head. Pure acoustic runs are not
// pinned to attachments and stay valid. It runs in the ingest transaction
// that supersedes the attachment.
func InvalidateSpeakerMappingTx(ctx context.Context, tx *sql.Tx, attachmentID string) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM audio_analysis_runs WHERE capability='speaker' AND EXISTS (SELECT 1 FROM json_each(source_attachment_ids_json) e WHERE e.value=?)`,
		attachmentID)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx,
			`UPDATE audio_analysis_runs SET status='invalidated',active=0,updated_at=? WHERE id=?`,
			time.Now().UnixMilli(), id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE audio_analysis_heads SET current_run_id=NULL WHERE current_run_id=?`, id); err != nil {
			return err
		}
	}
	return nil
}

// PurgeAudioAnalysisTx deletes every audio-analysis row and every audio job of
// the affected recordings. The recording range is selected once by the caller
// inside its redaction transaction and passed in. The audio job rows are
// deleted outright — including completed runs and legacy jobs without a run —
// together with their attempts, retry requests and dependency edges, so no
// idempotency key, input snapshot or lease metadata survives the forget.
// Non-audio jobs keep the caller's scrub treatment.
func PurgeAudioAnalysisTx(ctx context.Context, tx *sql.Tx, recordingIDs []string) error {
	if len(recordingIDs) == 0 {
		return nil
	}
	jobIDs, err := idsFromQuery(ctx, tx,
		`SELECT id FROM processing_jobs WHERE input_snapshot_id IN (`+placeholders(recordingIDs)+`) AND stage LIKE 'audio\_%' ESCAPE '\'`,
		stringsToAny(recordingIDs)...)
	if err != nil {
		return err
	}
	jobIDs = uniqueStrings(jobIDs)
	// Dependencies first: the edge rows reference the job rows that are
	// deleted below, in both the parent and the child direction.
	for _, jobID := range jobIDs {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM processing_job_dependencies WHERE job_id=? OR dependency_id=?`, jobID, jobID); err != nil {
			return err
		}
	}
	// Audio heads, runs, events and speaker vectors reference the job rows, so
	// they are removed before the job rows themselves. A turn-level forget is
	// deliberately conservative: the whole recording's acoustic analysis is
	// invalidated and its vectors are deleted.
	for _, recordingID := range recordingIDs {
		if err := purgeAnalysisRecordingTx(ctx, tx, recordingID); err != nil {
			return err
		}
	}
	for _, jobID := range jobIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM processing_retry_requests WHERE job_id=?`, jobID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM processing_attempts WHERE job_id=?`, jobID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM processing_jobs WHERE id=?`, jobID); err != nil {
			return err
		}
	}
	return nil
}

// purgeAnalysisRecordingTx removes every audio-analysis row of one recording,
// dependencies first. Speaker vectors live in their own table and are deleted
// with the events.
func purgeAnalysisRecordingTx(ctx context.Context, tx *sql.Tx, recordingID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM speaker_turn_map WHERE recording_id=?`, recordingID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM audio_speaker_embeddings WHERE event_id IN (
		   SELECT e.id FROM audio_analysis_events e JOIN audio_analysis_runs r ON r.id=e.run_id WHERE r.recording_id=?)`,
		recordingID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM audio_analysis_events WHERE run_id IN (SELECT id FROM audio_analysis_runs WHERE recording_id=?)`,
		recordingID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM audio_analysis_heads WHERE recording_id=?`, recordingID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM audio_analysis_runs WHERE recording_id=?`, recordingID); err != nil {
		return err
	}
	return nil
}

// PurgeRetiredAudioTx deletes every audio-analysis row of a retired profile:
// speaker projection, speaker vectors, events, heads and runs. Queue tables
// are not owned here; the retirement coordinator deletes them from its list.
func PurgeRetiredAudioTx(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{"audio_speaker_embeddings", "audio_analysis_events", "audio_analysis_heads", "audio_analysis_runs", "speaker_turn_map"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return tablePurgeError(table, err)
		}
	}
	return nil
}

// AudioDigestQueries returns the audio-analysis rows hashed into the forget
// preview state guard, in stable hash order. Every query takes the affected
// conversation ID as its only bound argument.
func AudioDigestQueries() []DigestQuery {
	return []DigestQuery{
		{"speaker_turn_map", `SELECT * FROM speaker_turn_map WHERE recording_id IN (SELECT id FROM recordings WHERE conversation_id=?) ORDER BY run_id,turn_id`},
	}
}
