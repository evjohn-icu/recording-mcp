package memory

// Typed read models behind the app layer's conversation, audio and highlight
// views. Each method owns its SQL and its visibility guards: current-turn
// scoping (CurrentTurnPredicate / CurrentSpeechTurnPredicate), the ambient
// turn classification, the pending-forget barrier, the context-sync
// provenance bridge and the profile retirement fence. The app layer projects
// these rows into transport views and maps missing rows onto its typed
// errors; it never opens its own SQL.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// TurnAmbient reports whether one turn is classified as ambient sound. A
// turn without a turn_classes row is unclassified and therefore never
// ambient.
func (s *Store) TurnAmbient(ctx context.Context, turnID string) (bool, error) {
	return s.turnAmbient(ctx, turnID)
}

// ConversationExists reports whether the conversation row exists.
func (s *Store) ConversationExists(ctx context.Context, conversationID string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id=?)`, conversationID).Scan(&exists)
	return exists, err
}

// RecordingExists reports whether the recording row exists and belongs to
// the conversation.
func (s *Store) RecordingExists(ctx context.Context, conversationID, recordingID string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM recordings WHERE id=? AND conversation_id=?)`, recordingID, conversationID).Scan(&exists)
	return exists, err
}

// RecordingConversation resolves the conversation that owns one recording.
func (s *Store) RecordingConversation(ctx context.Context, recordingID string) (string, error) {
	var conversationID string
	err := s.db.QueryRowContext(ctx, `SELECT conversation_id FROM recordings WHERE id=?`, recordingID).Scan(&conversationID)
	return conversationID, err
}

// PrimaryRecordingID resolves the recording the conversation's own start
// time belongs to.
func (s *Store) PrimaryRecordingID(ctx context.Context, conversationID string) (string, error) {
	var recordingID string
	err := s.db.QueryRowContext(ctx, `SELECT recording_id FROM conversations WHERE id=?`, conversationID).Scan(&recordingID)
	return recordingID, err
}

// RecordingRow is one stored recording of a conversation: import metadata and
// the recording start. StartedAt is nil when the absolute time is unknown.
type RecordingRow struct {
	RecordingID       string
	StartedAt         *time.Time
	AbsoluteTimeKnown bool
	SourceFile        string
	SourceBytes       int64
	DurationMS        int64
}

// RecordingRows lists a conversation's recordings in stable id order. The
// rows are read fully before returning, so callers can run per-recording
// queries afterwards without holding the single SQLite connection.
func (s *Store) RecordingRows(ctx context.Context, conversationID string) ([]RecordingRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, recording_started_at, absolute_time_known, source_file, source_bytes, duration_ms FROM recordings WHERE conversation_id=? ORDER BY id`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RecordingRow{}
	for rows.Next() {
		var row RecordingRow
		var started sql.NullString
		if err := rows.Scan(&row.RecordingID, &started, &row.AbsoluteTimeKnown, &row.SourceFile, &row.SourceBytes, &row.DurationMS); err != nil {
			return nil, err
		}
		parsed, err := parseStartedAt(started)
		if err != nil {
			return nil, err
		}
		row.StartedAt = parsed
		out = append(out, row)
	}
	return out, rows.Err()
}

// CurrentNoteRowIDs collects the ids of the note rows the store currently
// reports for the conversation: every non-turn, non-conversation item of the
// current-state query.
func (s *Store) CurrentNoteRowIDs(ctx context.Context, conversationID string) (map[string]bool, error) {
	existing := map[string]bool{}
	offset := 0
	for {
		page, err := s.Query(ctx, Query{ConversationID: conversationID, Limit: 500, Offset: offset})
		if err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			switch it.Kind {
			case "turn", "conversation":
			default:
				existing[it.ID] = true
			}
		}
		if page.NextOffset == nil {
			break
		}
		offset = *page.NextOffset
	}
	return existing, nil
}

// CurrentNoteEvidence maps the current note rows' ids to their ordered
// evidence turn ids. Superseded revisions and ambient turns are not
// evidence.
func (s *Store) CurrentNoteEvidence(ctx context.Context, conversationID string) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ne.note_id, ne.turn_id FROM note_evidence ne
		 JOIN notes n ON n.id = ne.note_id JOIN turns t ON t.id=ne.turn_id
		 WHERE n.conversation_id=? AND `+CurrentSpeechTurnPredicate("t")+`
		 ORDER BY ne.note_id, ne.ordinal`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var noteID, turnID string
		if err := rows.Scan(&noteID, &turnID); err != nil {
			return nil, err
		}
		out[noteID] = append(out[noteID], turnID)
	}
	return out, rows.Err()
}

// SyncAudioState is the local download state of one provider recording,
// resolved through the source_attachments provenance bridge:
//
//	memory recording id M <- source_attachments.recording_id
//	provider pair (R,D)   <- json_extract(source_json,'$.recording_id'/'$.device_id')
//	sync_recordings       <- (recording_id=R, device_id=D)
//
// The memory id is a hash and sync_recordings stores the provider UUID, so no
// direct join exists; recordings.source_file is caller-supplied text and is
// never used to locate a file.
type SyncAudioState struct {
	ProviderRecordingID string
	DeviceID            string
	State               string
	StitchedPath        sql.NullString // sync_recordings.stitched_path is nullable
}

// SyncAudioState resolves the provider download state of one recording.
// Found is false when the recording has no context-sync provenance or no
// matching sync row.
func (s *Store) SyncAudioState(ctx context.Context, conversationID, recordingID string) (SyncAudioState, bool, error) {
	var device, provider sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT json_extract(source_json,'$.device_id'), json_extract(source_json,'$.recording_id')
		 FROM source_attachments WHERE conversation_id=? AND recording_id=? ORDER BY id LIMIT 1`,
		conversationID, recordingID).Scan(&device, &provider)
	if errors.Is(err, sql.ErrNoRows) {
		return SyncAudioState{}, false, nil
	}
	if err != nil {
		return SyncAudioState{}, false, err
	}
	if !device.Valid || !provider.Valid || strings.TrimSpace(device.String) == "" || strings.TrimSpace(provider.String) == "" {
		return SyncAudioState{}, false, nil
	}
	if RecordingID(device.String, provider.String) != recordingID {
		return SyncAudioState{}, false, nil
	}
	row := SyncAudioState{ProviderRecordingID: provider.String, DeviceID: device.String}
	err = s.db.QueryRowContext(ctx,
		`SELECT state, stitched_path FROM sync_recordings WHERE recording_id=? AND device_id=?`,
		row.ProviderRecordingID, row.DeviceID).Scan(&row.State, &row.StitchedPath)
	if errors.Is(err, sql.ErrNoRows) {
		return SyncAudioState{}, false, nil
	}
	if err != nil {
		return SyncAudioState{}, false, err
	}
	return row, true, nil
}

// ForgetCleanupPending reports whether a forget tombstone of the recording or
// its conversation is still awaiting external cleanup.
func (s *Store) ForgetCleanupPending(ctx context.Context, recordingID, conversationID string) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM forget_tombstones WHERE (recording_id=? OR (scope='conversation' AND conversation_id=?)) AND status!='complete')`,
		recordingID, conversationID).Scan(&pending)
	return pending, err
}

// TurnAudioWindow is one current turn's recording placement: the
// conversation and recording it belongs to and its global millisecond range.
// StartMS/EndMS are null when the turn has no known time.
type TurnAudioWindow struct {
	ConversationID string
	RecordingID    string
	StartMS        sql.NullInt64
	EndMS          sql.NullInt64
}

// TurnAudioWindow resolves one current turn's audio placement. A stale
// revision's turn is not current state and resolves to ErrNotFound.
func (s *Store) TurnAudioWindow(ctx context.Context, turnID string) (TurnAudioWindow, error) {
	var row TurnAudioWindow
	err := s.db.QueryRowContext(ctx,
		`SELECT conversation_id, recording_id, global_start_ms, global_end_ms FROM turns t WHERE t.id=? AND `+CurrentTurnPredicate("t"),
		turnID).Scan(&row.ConversationID, &row.RecordingID, &row.StartMS, &row.EndMS)
	if errors.Is(err, sql.ErrNoRows) {
		return TurnAudioWindow{}, ErrNotFound
	}
	if err != nil {
		return TurnAudioWindow{}, err
	}
	return row, nil
}

// ForgottenAudioOverlap counts the forget tombstones the audio window
// intersects: any recording/conversation tombstone, any tombstone without
// bounds, or a bounded tombstone overlapping the window.
func (s *Store) ForgottenAudioOverlap(ctx context.Context, recordingID, conversationID string, startMS, endMS int64) (int, error) {
	var forbidden int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM forget_tombstones f WHERE (f.recording_id=? OR (f.scope='conversation' AND f.conversation_id=?)) AND (f.scope IN ('recording','conversation') OR f.start_ms IS NULL OR f.end_ms IS NULL OR (? < f.end_ms AND ? > f.start_ms))`,
		recordingID, conversationID, startMS, endMS).Scan(&forbidden)
	return forbidden, err
}

// BriefPersonIDs lists the person ids eligible as brief person selectors:
// confirmed speaker bindings whose revision still has an active attachment
// with a current speech turn, labelled either directly by the transcript or
// through the current diarization projection. The read runs inside one
// read-only snapshot; a retired profile fails the read with ErrProfileRetired.
func (s *Store) BriefPersonIDs(ctx context.Context) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := checkProfileRetired(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT b.person_id FROM speaker_bindings b JOIN turns t ON t.recording_id=b.recording_id AND `+currentSpeakerMatch("t", "b.speaker_scoped_id")+
			` JOIN attachment_turns at ON at.turn_id=t.id JOIN source_attachments a ON a.id=at.attachment_id
		 WHERE b.status='confirmed' AND b.person_id IS NOT NULL AND a.active=1 AND a.transcript_revision=b.transcript_revision AND `+CurrentSpeechTurnPredicate("t")+` ORDER BY b.person_id LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
