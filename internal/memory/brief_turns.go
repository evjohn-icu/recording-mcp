package memory

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

// BriefScope carries the explicit context brief scope selector into the
// read model. Kind is one of person, topic, conversation, project; project
// scopes union the explicit topic and conversation selectors.
type BriefScope struct {
	Kind            string
	PersonIDs       []string
	TopicIDs        []string
	ConversationIDs []string
}

// BriefTurn is the typed read-model row for one current speech turn selected
// for a context brief: source attachment identity and recording placement,
// plus the topic membership and confirmed person identities resolved in the
// same snapshot.
type BriefTurn struct {
	ID                 string
	ConversationID     string
	RecordingID        string
	SpeakerScopedID    string
	Text               string
	SourceAttachmentID string
	TranscriptRevision string
	GlobalStartMS      sql.NullInt64
	GlobalEndMS        sql.NullInt64
	StartedAt          sql.NullString
	TopicIDs           []string
	PersonIDs          []string
}

// BriefTurns reads one transaction snapshot and applies the explicit scope as
// a hard SQL filter over current speech turns (CurrentSpeechTurnPredicate).
// Legacy turns without a current source attachment stay eligible; superseded
// revisions and ambient turns cannot become current evidence. Topic membership
// and confirmed identity bindings are resolved per turn in the same snapshot:
// person identities only come from confirmed bindings whose revision still has
// an active attachment with a current turn. The scan is capped at the
// deterministic 5000 turn safety cap (LIMIT 5001 detects the cap); capped
// reports that the cap truncated the candidate set. Scope matching beyond the
// SQL pushdown is applied by BriefScopeMatches on the enriched turns.
func BriefTurns(ctx context.Context, tx *sql.Tx, scope BriefScope) ([]BriefTurn, bool, error) {
	if err := checkProfileRetired(ctx, tx); err != nil {
		return nil, false, err
	}
	filterSQL, filterArgs := briefScopeFilter(scope)
	query := `SELECT t.id,t.conversation_id,t.recording_id,COALESCE(t.speaker_scoped_id,''),t.content,t.global_start_ms,t.global_end_ms,r.recording_started_at,COALESCE((SELECT a.id FROM attachment_turns at JOIN source_attachments a ON a.id=at.attachment_id WHERE at.turn_id=t.id AND a.active=1 ORDER BY a.id LIMIT 1),''),COALESCE((SELECT a.transcript_revision FROM attachment_turns at JOIN source_attachments a ON a.id=at.attachment_id WHERE at.turn_id=t.id AND a.active=1 ORDER BY a.id LIMIT 1),'') FROM turns t JOIN recordings r ON r.id=t.recording_id WHERE ` + CurrentSpeechTurnPredicate("t") + ` AND ` + filterSQL + ` ORDER BY t.id LIMIT 5001`
	rows, err := tx.QueryContext(ctx, query, filterArgs...)
	if err != nil {
		return nil, false, err
	}
	var all []BriefTurn
	for rows.Next() {
		var x BriefTurn
		if err = rows.Scan(&x.ID, &x.ConversationID, &x.RecordingID, &x.SpeakerScopedID, &x.Text, &x.GlobalStartMS, &x.GlobalEndMS, &x.StartedAt, &x.SourceAttachmentID, &x.TranscriptRevision); err != nil {
			rows.Close()
			return nil, false, err
		}
		all = append(all, x)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, false, err
	}
	rows.Close()
	sourceCapped := len(all) > 5000
	if sourceCapped {
		all = all[:5000]
	}
	// Resolve current topic membership and confirmed identities in this snapshot.
	for i := range all {
		rs, e := tx.QueryContext(ctx, `SELECT topic_id FROM turn_topics WHERE turn_id=? ORDER BY topic_id`, all[i].ID)
		if e != nil {
			return nil, false, e
		}
		for rs.Next() {
			var v string
			if e = rs.Scan(&v); e != nil {
				rs.Close()
				return nil, false, e
			}
			all[i].TopicIDs = append(all[i].TopicIDs, v)
		}
		if e = rs.Err(); e != nil {
			rs.Close()
			return nil, false, e
		}
		rs.Close()
		if all[i].SpeakerScopedID != "" {
			rs, e = tx.QueryContext(ctx, `SELECT b.person_id FROM speaker_bindings b WHERE b.recording_id=? AND b.speaker_scoped_id=? AND b.status='confirmed' AND b.person_id IS NOT NULL AND b.transcript_revision=? AND EXISTS(SELECT 1 FROM turns t JOIN attachment_turns at ON at.turn_id=t.id JOIN source_attachments a ON a.id=at.attachment_id WHERE t.id=? AND t.recording_id=b.recording_id AND t.speaker_scoped_id=b.speaker_scoped_id AND a.active=1 AND a.transcript_revision=b.transcript_revision AND `+CurrentTurnPredicate("t")+`) ORDER BY b.version DESC LIMIT 1`, all[i].RecordingID, all[i].SpeakerScopedID, all[i].TranscriptRevision, all[i].ID)
			if e != nil {
				return nil, false, e
			}
			for rs.Next() {
				var v string
				if e = rs.Scan(&v); e != nil {
					rs.Close()
					return nil, false, e
				}
				all[i].PersonIDs = append(all[i].PersonIDs, v)
			}
			if e = rs.Err(); e != nil {
				rs.Close()
				return nil, false, e
			}
			rs.Close()
		}
	}
	return all, sourceCapped, nil
}

// BriefScopeMatches reports whether one enriched turn satisfies the explicit
// scope as a hard filter. It is the authoritative Go-side check complementing
// the SQL pushdown in BriefTurns: person scopes require the confirmed identity
// resolved during enrichment, and project scopes union explicit topic and
// conversation selectors.
func BriefScopeMatches(s BriefScope, x BriefTurn) bool {
	conv := slices.Contains(s.ConversationIDs, x.ConversationID)
	topic := briefSelectorIntersects(s.TopicIDs, x.TopicIDs)
	person := briefSelectorIntersects(s.PersonIDs, x.PersonIDs)
	if len(s.PersonIDs) > 0 && !person {
		return false
	}
	if s.Kind == "person" {
		return person
	}
	if s.Kind == "topic" {
		return topic
	}
	if s.Kind == "conversation" {
		return conv
	}
	if s.Kind == "project" && (len(s.TopicIDs) > 0 || len(s.ConversationIDs) > 0) {
		return (len(s.TopicIDs) > 0 && topic) || (len(s.ConversationIDs) > 0 && conv)
	}
	return false
}

func briefSelectorIntersects(a, b []string) bool {
	for _, x := range a {
		if slices.Contains(b, x) {
			return true
		}
	}
	return false
}

// briefScopeFilter renders the SQL pushdown for the explicit brief scope.
// Person scopes require a confirmed binding at the highest confirmed version
// for the turn's current transcript revision with an active attachment; topic
// and conversation selectors union.
func briefScopeFilter(s BriefScope) (string, []any) {
	clauses := []string{}
	args := []any{}
	if s.Kind == "person" {
		clauses = append(clauses, `EXISTS(SELECT 1 FROM speaker_bindings b JOIN attachment_turns at ON at.turn_id=t.id JOIN source_attachments a ON a.id=at.attachment_id WHERE b.recording_id=t.recording_id AND b.speaker_scoped_id=t.speaker_scoped_id AND b.status='confirmed' AND b.person_id IS NOT NULL AND b.person_id<>'' AND b.version=(SELECT MAX(b2.version) FROM speaker_bindings b2 WHERE b2.recording_id=b.recording_id AND b2.speaker_scoped_id=b.speaker_scoped_id AND b2.transcript_revision=b.transcript_revision AND b2.status='confirmed' AND b2.person_id IS NOT NULL AND b2.person_id<>'') AND b.person_id IN (`+placeholders(s.PersonIDs)+`) AND a.active=1 AND a.transcript_revision=b.transcript_revision)`)
		for _, x := range s.PersonIDs {
			args = append(args, x)
		}
		return strings.Join(clauses, " AND "), args
	}
	union := []string{}
	if len(s.TopicIDs) > 0 {
		union = append(union, `EXISTS(SELECT 1 FROM turn_topics tt WHERE tt.turn_id=t.id AND tt.topic_id IN (`+placeholders(s.TopicIDs)+`))`)
		for _, x := range s.TopicIDs {
			args = append(args, x)
		}
	}
	if len(s.ConversationIDs) > 0 {
		union = append(union, `t.conversation_id IN (`+placeholders(s.ConversationIDs)+`)`)
		for _, x := range s.ConversationIDs {
			args = append(args, x)
		}
	}
	return "(" + strings.Join(union, " OR ") + ")", args
}
