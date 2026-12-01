package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"recordingmcp/internal/diarization"
)

// Community-1 diarization produces run-local anonymous speaker labels that
// never exist in the transcript itself. This file owns the durable projection
// that connects them to turns: speaker_turn_map holds one row per
// conservatively attributable (run, turn) pair, carrying the run-scoped label
// `diar:<run_id>:<label>`. Because the run id is part of the label, a rerun
// (new generation → new run id) can never inherit a confirmed identity, and
// because every read resolves the label through the recording's current
// diarization run, a queued/running/failed rerun hides the previous labels
// immediately.
//
// The projection is written by exactly two transactions:
//   - the diarization commit (audioanalysis.Store.Commit) after the events are
//     persisted, so a committed run and its projection appear atomically;
//   - IngestTranscript, so a revision supersede or correction re-projects the
//     new revision's turns without touching the immutable asrinput snapshot.
//
// The conservative attribution rules live in internal/diarization and are
// shared with the v27 schema migration's one-shot backfill; keep the loading
// SQL of the two call sites in sync. Nothing here modifies turns, source
// attachments or asrinput JSON.

// speakerTurnMapGuard is the shared visibility guard for projection rows: the
// row's run must still be the recording's current, active, succeeded
// diarization run. It keeps the projection invisible from the moment a newer
// generation is enqueued (which invalidates the old run and clears the rows)
// until the rerun commits, whatever the stale worker or a crash leaves behind.
func speakerTurnMapGuard(mapAlias string) string {
	return "EXISTS(SELECT 1 FROM audio_analysis_runs stm_r JOIN audio_analysis_heads stm_h" +
		" ON stm_h.recording_id=stm_r.recording_id AND stm_h.capability='diarization' AND stm_h.current_run_id=stm_r.id" +
		" WHERE stm_r.id=" + mapAlias + ".run_id AND stm_r.active=1 AND stm_r.status='succeeded')"
}

// speakerTurnMapJoin returns the guard-filtered LEFT JOIN that exposes the
// current diarization label of a turn row. alias must name the turns table or
// its alias in the caller's query.
func speakerTurnMapJoin(turnAlias string) string {
	return " LEFT JOIN speaker_turn_map stm ON stm.turn_id=" + turnAlias + ".id AND " + speakerTurnMapGuard("stm")
}

// currentSpeakerMatch accepts a transcript label or a visible diarization
// label. SQL expressions are supplied by the query, never by API input.
func currentSpeakerMatch(turnAlias, labelExpr string) string {
	return "(" + turnAlias + ".speaker_scoped_id=" + labelExpr +
		" OR EXISTS(SELECT 1 FROM speaker_turn_map stm WHERE stm.turn_id=" + turnAlias + ".id" +
		" AND stm.speaker_scoped_id=" + labelExpr + " AND " + speakerTurnMapGuard("stm") + "))"
}

// effectiveSpeakerExpr returns the turn's effective speaker label expression:
// the transcript's own ASR label when present, otherwise the projected
// diarization label. Because the projection skips turns that already carry an
// ASR label, the two sources never disagree.
func effectiveSpeakerExpr(turnAlias string) string {
	return "COALESCE(" + turnAlias + ".speaker_scoped_id,stm.speaker_scoped_id)"
}

// RefreshSpeakerTurnMapTx recomputes the diarization speaker projection of one
// recording inside the caller's transaction: the previous rows are deleted and,
// when a current diarization run exists, the current turns are re-attributed
// from that run's speaker segments. With no current run the projection is left
// empty, which is exactly the state a new generation's enqueue requires.
func RefreshSpeakerTurnMapTx(ctx context.Context, tx *sql.Tx, recordingID string) error {
	if strings.TrimSpace(recordingID) == "" {
		return errors.New("memory: refresh speaker turn map: recording id is required")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM speaker_turn_map WHERE recording_id=?`, recordingID); err != nil {
		return fmt.Errorf("memory: refresh speaker turn map: clear: %w", err)
	}
	var runID string
	var runStartMS int64
	err := tx.QueryRowContext(ctx,
		`SELECT r.id,r.start_ms FROM audio_analysis_runs r
		 JOIN audio_analysis_heads h ON h.recording_id=r.recording_id AND h.capability='diarization' AND h.current_run_id=r.id
		 WHERE r.recording_id=? AND r.active=1 AND r.status='succeeded'`, recordingID).
		Scan(&runID, &runStartMS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("memory: refresh speaker turn map: current run: %w", err)
	}

	segments, err := diarizationSegments(ctx, tx, runID, runStartMS)
	if err != nil {
		return err
	}
	turns, err := currentTurnsForSpeakerProjection(ctx, tx, recordingID)
	if err != nil {
		return err
	}
	assignments := diarization.AssignSpeakers(turns, segments)
	ids := make([]string, 0, len(assignments))
	for id := range assignments {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, turnID := range ids {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO speaker_turn_map(run_id,recording_id,turn_id,speaker_scoped_id) VALUES(?,?,?,?)`,
			runID, recordingID, turnID, diarization.Label(runID, assignments[turnID])); err != nil {
			return fmt.Errorf("memory: refresh speaker turn map: insert: %w", err)
		}
	}
	return nil
}

// diarizationSegments loads one run's speaker segments converted to the
// recording clock. Keep this loading shape in sync with the v27 migration
// backfill. Unknown or malformed payloads are skipped: a projection may lag
// the events but never misattribute them.
func diarizationSegments(ctx context.Context, q queryer, runID string, runStartMS int64) ([]diarization.Segment, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT start_ms,end_ms,payload_json FROM audio_analysis_events
		 WHERE run_id=? AND event_type='speaker_segment' ORDER BY start_ms,end_ms,id`, runID)
	if err != nil {
		return nil, fmt.Errorf("memory: refresh speaker turn map: segments: %w", err)
	}
	defer rows.Close()
	out := []diarization.Segment{}
	for rows.Next() {
		var startMS, endMS int64
		var payload string
		if err := rows.Scan(&startMS, &endMS, &payload); err != nil {
			return nil, fmt.Errorf("memory: refresh speaker turn map: segments: %w", err)
		}
		speaker, ambiguous, ok := diarization.ParseSegmentPayload([]byte(payload))
		if !ok {
			continue
		}
		out = append(out, diarization.Segment{
			StartMS:   runStartMS + startMS,
			EndMS:     runStartMS + endMS,
			Speaker:   speaker,
			Ambiguous: ambiguous,
		})
	}
	return out, rows.Err()
}

// currentTurnsForSpeakerProjection loads the recording's current turns with
// the fields the conservative attribution needs.
func currentTurnsForSpeakerProjection(ctx context.Context, q queryer, recordingID string) ([]diarization.Turn, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id,global_start_ms,global_end_ms,speaker_scoped_id FROM turns
		 WHERE recording_id=? AND `+CurrentTurnPredicate("turns"), recordingID)
	if err != nil {
		return nil, fmt.Errorf("memory: refresh speaker turn map: turns: %w", err)
	}
	defer rows.Close()
	out := []diarization.Turn{}
	for rows.Next() {
		var turn diarization.Turn
		var start, end sql.NullInt64
		var speaker sql.NullString
		if err := rows.Scan(&turn.ID, &start, &end, &speaker); err != nil {
			return nil, fmt.Errorf("memory: refresh speaker turn map: turns: %w", err)
		}
		if start.Valid {
			value := start.Int64
			turn.GlobalStartMS = &value
		}
		if end.Valid {
			value := end.Int64
			turn.GlobalEndMS = &value
		}
		if speaker.Valid {
			value := speaker.String
			turn.SpeakerScopedID = &value
		}
		out = append(out, turn)
	}
	return out, rows.Err()
}

// diarLabelCurrent reports whether a diarization label still belongs to the
// recording's current projection. Non-diarization labels (transcript speaker
// labels) are always current. It is the shared guard that rejects a proposal
// or confirmation racing a rerun: once the new generation is enqueued, the old
// run's label can no longer gain or change an identity.
func diarLabelCurrent(ctx context.Context, q queryer, recordingID, label string) (bool, error) {
	if !diarization.IsLabel(label) {
		return true, nil
	}
	var count int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM speaker_turn_map stm WHERE stm.recording_id=? AND stm.speaker_scoped_id=? AND `+speakerTurnMapGuard("stm"),
		recordingID, label).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("memory: diarization label currency: %w", err)
	}
	return count > 0, nil
}
