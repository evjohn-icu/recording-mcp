package memory

import (
	"context"
	"database/sql"
)

// Typed reads feeding the context brief projection. The brief projects
// current user-authored highlights and derived notes onto the evidence turns
// selected by its snapshot; these methods keep that artifact SQL in the
// store. Every read runs on the caller's read transaction so the whole brief
// stays one consistent snapshot, rows keep their deterministic order, and
// errors surface to the caller which owns the legacy no-such-table fallbacks.
// An empty id list binds the previous NULL IN-list form and matches nothing.

// BriefHighlight is one user-authored memory highlight row that feeds the
// brief's follow-up projection.
type BriefHighlight struct {
	ID                 string
	Tag                string
	Note               string
	TurnID             string
	RecordingID        string
	Version            int64
	AnchorKind         string
	StartMS            sql.NullInt64
	EndMS              sql.NullInt64
	AttachmentID       string
	TranscriptRevision string
}

// BriefFollowUpHighlights returns current follow_up/question highlights
// whose source attachment is one of attachmentIDs, whose attachment is
// active and whose stored revision equals that attachment's current
// revision, ordered by id.
func BriefFollowUpHighlights(ctx context.Context, tx *sql.Tx, attachmentIDs []string) ([]BriefHighlight, error) {
	rows, err := tx.QueryContext(ctx, `SELECT h.id,h.tag,h.note_text,COALESCE(h.turn_id,''),h.recording_id,h.version,h.anchor_kind,h.start_ms,h.end_ms,h.source_attachment_id,h.transcript_revision FROM memory_highlights h JOIN source_attachments a ON a.id=h.source_attachment_id AND a.recording_id=h.recording_id AND a.conversation_id=h.conversation_id AND a.active=1 AND a.transcript_revision=h.transcript_revision WHERE h.tag IN ('follow_up','question') AND h.source_attachment_id IN (`+briefInClause(len(attachmentIDs))+`) ORDER BY h.id`, stringsToAny(attachmentIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BriefHighlight
	for rows.Next() {
		var h BriefHighlight
		if err := rows.Scan(&h.ID, &h.Tag, &h.Note, &h.TurnID, &h.RecordingID, &h.Version, &h.AnchorKind, &h.StartMS, &h.EndMS, &h.AttachmentID, &h.TranscriptRevision); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// BriefHighlightOverlapTurns lists the current, non-ambient turn ids of the
// highlight's attachment whose recording-time span overlaps the highlight's
// time anchor, ordered by id. known reports whether the anchor is a
// supported time anchor with valid bounds; false means the caller skips the
// highlight.
func BriefHighlightOverlapTurns(ctx context.Context, tx *sql.Tx, h BriefHighlight) (turnIDs []string, known bool, err error) {
	var overlap string
	var overlapArgs []any
	switch h.AnchorKind {
	case "point":
		if !h.StartMS.Valid {
			return nil, false, nil
		}
		overlap = `t.global_start_ms<=? AND t.global_end_ms>?`
		overlapArgs = []any{h.StartMS.Int64, h.StartMS.Int64}
	case "range":
		if !h.StartMS.Valid || !h.EndMS.Valid {
			return nil, false, nil
		}
		overlap = `t.global_start_ms<? AND t.global_end_ms>?`
		overlapArgs = []any{h.EndMS.Int64, h.StartMS.Int64}
	default:
		return nil, false, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id FROM attachment_turns at JOIN turns t ON t.id=at.turn_id WHERE at.attachment_id=? AND t.global_start_ms IS NOT NULL AND t.global_end_ms IS NOT NULL AND `+overlap+` AND `+CurrentTurnPredicate("t")+` AND NOT EXISTS(SELECT 1 FROM turn_classes tc WHERE tc.turn_id=t.id AND tc.class='ambient') ORDER BY t.id`, append([]any{h.AttachmentID}, overlapArgs...)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var tid string
		if err := rows.Scan(&tid); err != nil {
			return nil, false, err
		}
		turnIDs = append(turnIDs, tid)
	}
	return turnIDs, true, rows.Err()
}

// BriefNote is one current derived note row considered by the brief.
// TopicIDsJSON stays encoded so the caller keeps its original decode point
// after per-note evidence validation.
type BriefNote struct {
	ID                string
	ConversationID    string
	Kind              string
	Summary           string
	AnnotationVersion string
	TopicIDsJSON      string
}

// BriefScopedNotes returns derived notes that are current (not built from a
// superseded attachment), whose primary evidence turn is not ambient and
// that cite at least one of turnIDs, ordered by id.
func BriefScopedNotes(ctx context.Context, tx *sql.Tx, turnIDs []string) ([]BriefNote, error) {
	rows, err := tx.QueryContext(ctx, `SELECT n.id,n.conversation_id,n.kind,n.summary,n.annotation_version,n.topic_ids_json FROM notes n WHERE NOT `+NoteStalePredicate("n")+` AND NOT EXISTS(SELECT 1 FROM note_evidence ne JOIN turn_classes tc ON tc.turn_id=ne.turn_id WHERE ne.note_id=n.id AND ne.ordinal=0 AND tc.class='ambient') AND EXISTS(SELECT 1 FROM note_evidence scope_e WHERE scope_e.note_id=n.id AND scope_e.turn_id IN (`+briefInClause(len(turnIDs))+`)) ORDER BY n.id`, stringsToAny(turnIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BriefNote
	for rows.Next() {
		var n BriefNote
		if err := rows.Scan(&n.ID, &n.ConversationID, &n.Kind, &n.Summary, &n.AnnotationVersion, &n.TopicIDsJSON); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// BriefNoteEvidenceTurns lists the evidence turn ids of one note ordered by
// evidence ordinal, then turn id.
func BriefNoteEvidenceTurns(ctx context.Context, tx *sql.Tx, noteID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT turn_id FROM note_evidence WHERE note_id=? ORDER BY ordinal,turn_id`, noteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var tid string
		if err := rows.Scan(&tid); err != nil {
			return nil, err
		}
		out = append(out, tid)
	}
	return out, rows.Err()
}

// BriefCitingNote identifies a derived note citing one of the brief's
// selected turns for the source manifest, whatever its staleness state; the
// caller keeps only notes whose entry survived projection.
type BriefCitingNote struct {
	ID             string
	Version        string
	ConversationID string
}

// BriefCitingNotes lists notes citing at least one of turnIDs, ordered by id.
func BriefCitingNotes(ctx context.Context, tx *sql.Tx, turnIDs []string) ([]BriefCitingNote, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,annotation_version,conversation_id FROM notes WHERE EXISTS(SELECT 1 FROM note_evidence ne WHERE ne.note_id=notes.id AND ne.turn_id IN (`+briefInClause(len(turnIDs))+`)) ORDER BY id`, stringsToAny(turnIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BriefCitingNote
	for rows.Next() {
		var n BriefCitingNote
		if err := rows.Scan(&n.ID, &n.Version, &n.ConversationID); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// BriefCitingHighlight identifies a memory highlight anchored to one of the
// brief's selected turns for the source manifest, whatever its active state;
// the caller keeps only highlights whose entry survived projection.
type BriefCitingHighlight struct {
	ID             string
	Version        int64
	ConversationID string
}

// BriefCitingHighlights lists highlights whose source attachment has at
// least one of turnIDs attached, ordered by id.
func BriefCitingHighlights(ctx context.Context, tx *sql.Tx, turnIDs []string) ([]BriefCitingHighlight, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,version,conversation_id FROM memory_highlights WHERE EXISTS(SELECT 1 FROM attachment_turns at WHERE at.attachment_id=memory_highlights.source_attachment_id AND at.turn_id IN (`+briefInClause(len(turnIDs))+`)) ORDER BY id`, stringsToAny(turnIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BriefCitingHighlight
	for rows.Next() {
		var h BriefCitingHighlight
		if err := rows.Scan(&h.ID, &h.Version, &h.ConversationID); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// briefInClause renders an IN (...) selector for the brief reads; an empty
// id list binds no arguments and matches nothing.
func briefInClause(n int) string {
	if n == 0 {
		return "NULL"
	}
	return placeholders(make([]string, n))
}
