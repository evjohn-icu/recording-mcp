package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"sort"

	"recordingmcp/internal/diarization"
)

// speakerTurnMapStatements adds the durable diarization→transcript speaker
// projection. One row per conservatively attributable (run, turn) pair maps
// the run-scoped anonymous label `diar:<run_id>:<label>` onto the turn; the
// read layer overlays it onto turns that carry no ASR speaker label. The table
// holds no vectors and no source text: rows are deleted by the diarization
// commit refresh, the ingest supersede refresh, the enqueue of a new
// generation, and every forget scope.
var speakerTurnMapStatements = []string{
	`CREATE TABLE IF NOT EXISTS speaker_turn_map (
		run_id TEXT NOT NULL REFERENCES audio_analysis_runs(id) ON DELETE CASCADE,
		recording_id TEXT NOT NULL,
		turn_id TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
		speaker_scoped_id TEXT NOT NULL,
		PRIMARY KEY(run_id,turn_id)
	);`,
	`CREATE INDEX IF NOT EXISTS speaker_turn_map_turn ON speaker_turn_map(recording_id,turn_id);`,
	`CREATE INDEX IF NOT EXISTS speaker_turn_map_label ON speaker_turn_map(recording_id,speaker_scoped_id);`,
}

// speakerTurnMapMigration is version 27. The retirement fences follow the
// audio-analysis tables: a retired profile must not keep — or write — a
// projection that references deleted runs and turns. The run backfills the
// projection for every recording that already carries a current, succeeded
// diarization run, so an existing successful run never reads as "succeeded
// without labels" after the upgrade. The backfill is complete (no cap), runs
// exactly once inside this migration transaction, and uses the same shared
// attribution rules as memory.RefreshSpeakerTurnMapTx; keep the loading SQL in
// sync with that call site.
var speakerTurnMapMigration = migration{
	version:    27,
	name:       "speaker-turn-map",
	statements: append(append([]string{}, speakerTurnMapStatements...), retirementFenceStatements("speaker_turn_map")...),
	run:        applySpeakerTurnMapBackfill,
}

// applySpeakerTurnMapBackfill attributes the current turns of every recording
// with a current diarization run. A run that legitimately attributes nothing
// writes no rows, and a recording without a current run is skipped: both are
// final states, never recomputed on later starts.
func applySpeakerTurnMapBackfill(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT r.recording_id,r.id,r.start_ms FROM audio_analysis_runs r
		 JOIN audio_analysis_heads h ON h.recording_id=r.recording_id AND h.capability='diarization' AND h.current_run_id=r.id
		 WHERE r.active=1 AND r.status='succeeded' ORDER BY r.recording_id`)
	if err != nil {
		return fmt.Errorf("migration 27: backfill speaker turn map: candidates: %w", err)
	}
	type currentRun struct {
		recordingID string
		runID       string
		startMS     int64
	}
	runs := []currentRun{}
	for rows.Next() {
		var run currentRun
		if err := rows.Scan(&run.recordingID, &run.runID, &run.startMS); err != nil {
			rows.Close()
			return fmt.Errorf("migration 27: backfill speaker turn map: candidates: %w", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("migration 27: backfill speaker turn map: candidates: %w", err)
	}
	for _, run := range runs {
		segments, err := backfillSegments(ctx, tx, run.runID, run.startMS)
		if err != nil {
			return err
		}
		turns, err := backfillTurns(ctx, tx, run.recordingID)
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
				run.runID, run.recordingID, turnID, diarization.Label(run.runID, assignments[turnID])); err != nil {
				return fmt.Errorf("migration 27: backfill speaker turn map: insert: %w", err)
			}
		}
	}
	return nil
}

// backfillSegments loads one run's speaker segments in the recording clock.
func backfillSegments(ctx context.Context, tx *sql.Tx, runID string, runStartMS int64) ([]diarization.Segment, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT start_ms,end_ms,payload_json FROM audio_analysis_events
		 WHERE run_id=? AND event_type='speaker_segment' ORDER BY start_ms,end_ms,id`, runID)
	if err != nil {
		return nil, fmt.Errorf("migration 27: backfill speaker turn map: segments: %w", err)
	}
	defer rows.Close()
	out := []diarization.Segment{}
	for rows.Next() {
		var startMS, endMS int64
		var payload string
		if err := rows.Scan(&startMS, &endMS, &payload); err != nil {
			return nil, fmt.Errorf("migration 27: backfill speaker turn map: segments: %w", err)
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

// backfillTurns loads the current turns of one recording. The predicate mirrors
// memory.CurrentTurnPredicate: turns of superseded attachments are never
// attributed.
func backfillTurns(ctx context.Context, tx *sql.Tx, recordingID string) ([]diarization.Turn, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id,global_start_ms,global_end_ms,speaker_scoped_id FROM turns
		 WHERE recording_id=?
		   AND NOT EXISTS(SELECT 1 FROM attachment_turns at JOIN source_attachments a ON a.id=at.attachment_id
		                  WHERE at.turn_id=turns.id AND a.active=0)`, recordingID)
	if err != nil {
		return nil, fmt.Errorf("migration 27: backfill speaker turn map: turns: %w", err)
	}
	defer rows.Close()
	out := []diarization.Turn{}
	for rows.Next() {
		var turn diarization.Turn
		var start, end sql.NullInt64
		var speaker sql.NullString
		if err := rows.Scan(&turn.ID, &start, &end, &speaker); err != nil {
			return nil, fmt.Errorf("migration 27: backfill speaker turn map: turns: %w", err)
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
