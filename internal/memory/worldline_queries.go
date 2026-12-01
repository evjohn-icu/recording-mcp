package memory

import (
	"context"
	"database/sql"
)

// WorldlineSourceRow is one note/evidence join row of the worldline source
// scan: the header fields of a current (not stale) derived note together with
// one of its evidence turns, the turn's active source revision and the
// recording time basis.
type WorldlineSourceRow struct {
	NoteID             string
	ConversationID     string
	Kind               string
	Summary            string
	AnnotationVersion  string
	TopicsJSON         string
	TurnID             string
	RecordingID        string
	Text               string
	GlobalStartMS      *int64
	SpeakerScopedID    *string
	Revision           string
	RecordingStartedAt *string
	AbsoluteTimeKnown  bool
}

// TopicTitles returns every topic id and title keyed by id, for callers that
// label worldline claims with their note topics.
func (s *Store) TopicTitles(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,title FROM topics ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	titles := map[string]string{}
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		titles[id] = title
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return titles, nil
}

// WorldlineSourceRows joins every current note with its evidence turns'
// active source revisions, ordered by note id, evidence ordinal and revision,
// for the worldline source read model. Notes whose evidence includes an
// ambient turn are excluded entirely; the note-stale and current-speech-turn
// guards are the shared turnscope predicates.
func (s *Store) WorldlineSourceRows(ctx context.Context) ([]WorldlineSourceRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT n.id,n.conversation_id,n.kind,n.summary,n.annotation_version,n.topic_ids_json,
		t.id,t.recording_id,t.content,t.global_start_ms,t.speaker_scoped_id,a.transcript_revision,
		r.recording_started_at,r.absolute_time_known
		FROM notes n JOIN note_evidence ne ON ne.note_id=n.id
		JOIN turns t ON t.id=ne.turn_id JOIN attachment_turns at ON at.turn_id=t.id
		JOIN source_attachments a ON a.id=at.attachment_id AND a.active=1
		JOIN recordings r ON r.id=t.recording_id
		WHERE NOT `+NoteStalePredicate("n")+` AND `+CurrentSpeechTurnPredicate("t")+`
		AND NOT EXISTS(SELECT 1 FROM note_evidence ne2 JOIN turn_classes tc2 ON tc2.turn_id=ne2.turn_id AND tc2.class='ambient' WHERE ne2.note_id=n.id)
		ORDER BY n.id,ne.ordinal,a.transcript_revision`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorldlineSourceRow{}
	for rows.Next() {
		var row WorldlineSourceRow
		var startMS sql.NullInt64
		var scoped, started sql.NullString
		if err := rows.Scan(&row.NoteID, &row.ConversationID, &row.Kind, &row.Summary, &row.AnnotationVersion, &row.TopicsJSON,
			&row.TurnID, &row.RecordingID, &row.Text, &startMS, &scoped, &row.Revision, &started, &row.AbsoluteTimeKnown); err != nil {
			return nil, err
		}
		if startMS.Valid {
			row.GlobalStartMS = &startMS.Int64
		}
		if scoped.Valid {
			row.SpeakerScopedID = &scoped.String
		}
		if started.Valid {
			row.RecordingStartedAt = &started.String
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return out, nil
}

// WorldlineEvidenceTurn is the current evidence snapshot of one turn cited by
// a temporal event: the active source revision's conversation, recording,
// text, position and scoped speaker.
type WorldlineEvidenceTurn struct {
	ConversationID  string
	RecordingID     string
	Text            string
	GlobalStartMS   *int64
	Revision        string
	SpeakerScopedID *string
}

// WorldlineEvidenceTurn resolves one turn for worldline event claims. Only
// the turn's active attachment matches and the turn must not be ambient:
// a missing, superseded or ambient turn returns sql.ErrNoRows, exactly like
// the query this method replaces. Callers compare Revision against the
// event's own reference themselves.
func (s *Store) WorldlineEvidenceTurn(ctx context.Context, turnID string) (WorldlineEvidenceTurn, error) {
	var turn WorldlineEvidenceTurn
	var startMS sql.NullInt64
	var scoped sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT t.conversation_id,t.recording_id,t.content,t.global_start_ms,a.transcript_revision,t.speaker_scoped_id
		FROM turns t JOIN attachment_turns at ON at.turn_id=t.id
		JOIN source_attachments a ON a.id=at.attachment_id AND a.active=1
		WHERE t.id=? AND NOT EXISTS(SELECT 1 FROM turn_classes tc WHERE tc.turn_id=t.id AND tc.class='ambient')`, turnID).
		Scan(&turn.ConversationID, &turn.RecordingID, &turn.Text, &startMS, &turn.Revision, &scoped)
	if err != nil {
		return turn, err
	}
	if startMS.Valid {
		turn.GlobalStartMS = &startMS.Int64
	}
	if scoped.Valid {
		turn.SpeakerScopedID = &scoped.String
	}
	return turn, nil
}

// CurrentTurnSource is the current source state of one turn: the conversation
// and recording it belongs to and the transcript revision of its active
// source attachment.
type CurrentTurnSource struct {
	ConversationID string
	RecordingID    string
	Revision       string
}

// CurrentTurnSource resolves a current, non-ambient turn's source identity.
// A missing, superseded or ambient turn returns sql.ErrNoRows, which callers
// treat as a stale source reference.
func (s *Store) CurrentTurnSource(ctx context.Context, turnID string) (CurrentTurnSource, error) {
	var source CurrentTurnSource
	err := s.db.QueryRowContext(ctx, `SELECT t.conversation_id,t.recording_id,a.transcript_revision
		FROM turns t JOIN attachment_turns at ON at.turn_id=t.id
		JOIN source_attachments a ON a.id=at.attachment_id
		WHERE t.id=? AND a.active=1
		AND NOT EXISTS(SELECT 1 FROM turn_classes tc WHERE tc.turn_id=t.id AND tc.class='ambient')`, turnID).
		Scan(&source.ConversationID, &source.RecordingID, &source.Revision)
	return source, err
}

// CurrentSpeakerAtRevision returns the recording and scoped speaker label of
// one turn at an exact transcript revision, excluding ambient turns: the
// guard behind worldline change evidence. An unset label resolves to the
// empty string and never matches a projection.
func (s *Store) CurrentSpeakerAtRevision(ctx context.Context, turnID, revision string) (recordingID, speakerScopedID string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT t.recording_id,COALESCE(t.speaker_scoped_id,'') FROM turns t JOIN attachment_turns at ON at.turn_id=t.id JOIN source_attachments a ON a.id=at.attachment_id AND a.active=1 WHERE t.id=? AND a.transcript_revision=? AND NOT EXISTS(SELECT 1 FROM turn_classes tc WHERE tc.turn_id=t.id AND tc.class='ambient')`, turnID, revision).
		Scan(&recordingID, &speakerScopedID)
	return recordingID, speakerScopedID, err
}

// SpeakerAtRevision returns the recording and scoped speaker label of one
// turn at an exact transcript revision without the ambient exclusion, so a
// recorded subject reference stays verifiable even when the turn is ambient
// audio. An unset label resolves to the empty string.
func (s *Store) SpeakerAtRevision(ctx context.Context, turnID, revision string) (recordingID, speakerScopedID string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT t.recording_id,COALESCE(t.speaker_scoped_id,'') FROM turns t JOIN attachment_turns at ON at.turn_id=t.id JOIN source_attachments a ON a.id=at.attachment_id AND a.active=1 WHERE t.id=? AND a.transcript_revision=?`, turnID, revision).
		Scan(&recordingID, &speakerScopedID)
	return recordingID, speakerScopedID, err
}

// SourceNoteSnapshot is the current annotation state of one derived note for
// worldline source version checks.
type SourceNoteSnapshot struct {
	AnnotationVersion string
	Kind              string
	Summary           string
	TopicsJSON        string
}

// SourceNoteSnapshot loads a note's version-bearing fields while the note is
// current: a missing note or one whose derived artifact is marked stale
// returns sql.ErrNoRows.
func (s *Store) SourceNoteSnapshot(ctx context.Context, noteID string) (SourceNoteSnapshot, error) {
	var snapshot SourceNoteSnapshot
	err := s.db.QueryRowContext(ctx, `SELECT n.annotation_version,n.kind,n.summary,n.topic_ids_json FROM notes n LEFT JOIN derived_artifacts da ON da.kind='note' AND da.artifact_id=n.id WHERE n.id=? AND COALESCE(da.stale,0)=0`, noteID).
		Scan(&snapshot.AnnotationVersion, &snapshot.Kind, &snapshot.Summary, &snapshot.TopicsJSON)
	return snapshot, err
}
