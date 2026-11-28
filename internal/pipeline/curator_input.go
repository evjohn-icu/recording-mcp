package pipeline

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"recordingmcp/internal/memory"
	"recordingmcp/internal/semantic"
	"recordingmcp/internal/topiccandidate"
)

const maxCuratorInputBytes = 2 << 20

type CuratorTopic struct {
	ID                  string     `json:"id"`
	Title               string     `json:"title"`
	ConversationIDs     []string   `json:"conversation_ids"`
	ConversationTitles  []string   `json:"conversation_titles"`
	LexicalRank         int        `json:"lexical_rank"`
	SemanticRank        int        `json:"semantic_rank"`
	EarliestMentionedAt *time.Time `json:"earliest_mentioned_at"`
	LatestMentionedAt   *time.Time `json:"latest_mentioned_at"`
}
type CuratorEvidence struct {
	SourceNoteID      string   `json:"source_note_id"`
	SourceNoteVersion string   `json:"source_note_version"`
	TopicIDs          []string `json:"topic_ids"`
	Kind              string   `json:"kind"`
	Summary           string   `json:"summary"`
	EvidenceTurnIDs   []string `json:"evidence_turn_ids"`
}
type CuratorInput struct {
	Version                string            `json:"version"`
	ConversationID         string            `json:"conversation_id"`
	AnnotationVersion      string            `json:"annotation_version"`
	SourceFingerprint      string            `json:"source_fingerprint"`
	SemanticStatus         string            `json:"semantic_status"`
	Truncated              bool              `json:"truncated"`
	TargetTopics           []CuratorTopic    `json:"target_topics"`
	TargetEvidence         []CuratorEvidence `json:"target_evidence"`
	OtherTopics            []CuratorTopic    `json:"other_topics"`
	OtherEvidence          []CuratorEvidence `json:"other_evidence"`
	AllowedEvidenceTurnIDs []string          `json:"allowed_evidence_turn_ids"`
	sourceManifest         string
}
type curatorNote struct {
	CuratorEvidence
	ConversationID    string
	ConversationTitle string
}
type curatorTurn struct {
	ID             string
	Content        string
	ConversationID string
	AttachmentID   string
	Revision       string
	ContentHash    string
	TopicIDs       []string
	MentionedAt    *time.Time
}
type curatorSources struct {
	Topics    map[string]string
	Notes     []curatorNote
	Turns     map[string]curatorTurn
	Revision  string
	Truncated bool
}
type curatorQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func curatorHash(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func readCuratorSources(ctx context.Context, q curatorQueryer, conversationID string) (curatorSources, error) {
	s := curatorSources{Topics: map[string]string{}, Notes: []curatorNote{}, Turns: map[string]curatorTurn{}}
	if err := q.QueryRowContext(ctx, `SELECT annotation_version FROM conversations WHERE id=?`, conversationID).Scan(&s.Revision); err != nil {
		return s, err
	}
	rows, err := q.QueryContext(ctx, `SELECT id,title FROM topics ORDER BY id`)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var id, title string
		if err = rows.Scan(&id, &title); err != nil {
			rows.Close()
			return s, err
		}
		s.Topics[id] = title
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return s, err
	}
	rows, err = q.QueryContext(ctx, `SELECT t.id,t.content,t.conversation_id,COALESCE(a.id,''),COALESCE(a.transcript_revision,t.transcript_version),COALESCE(a.content_sha256,t.source_sha256),r.recording_started_at,t.global_start_ms,COALESCE((SELECT json_group_array(topic_id) FROM (SELECT topic_id FROM turn_topics WHERE turn_id=t.id ORDER BY topic_id)),'[]') FROM turns t LEFT JOIN attachment_turns at ON at.turn_id=t.id LEFT JOIN source_attachments a ON a.id=at.attachment_id AND a.active=1 LEFT JOIN recordings r ON r.id=t.recording_id WHERE `+memory.CurrentSpeechTurnPredicate("t")+` ORDER BY t.id,a.id`)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var turn curatorTurn
		var started sql.NullString
		var offset sql.NullInt64
		var topics string
		if err = rows.Scan(&turn.ID, &turn.Content, &turn.ConversationID, &turn.AttachmentID, &turn.Revision, &turn.ContentHash, &started, &offset, &topics); err != nil {
			rows.Close()
			return s, err
		}
		if err = json.Unmarshal([]byte(topics), &turn.TopicIDs); err != nil {
			rows.Close()
			return s, err
		}
		if started.Valid && offset.Valid {
			if tm, e := time.Parse(time.RFC3339Nano, started.String); e == nil {
				tm = tm.Add(time.Duration(offset.Int64) * time.Millisecond).UTC()
				turn.MentionedAt = &tm
			}
		}
		s.Turns[turn.ID] = turn
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return s, err
	}
	rows, err = q.QueryContext(ctx, `SELECT n.id,n.annotation_version,n.conversation_id,c.title,n.topic_ids_json,n.kind,n.summary,COALESCE((SELECT json_group_array(turn_id) FROM (SELECT turn_id FROM note_evidence WHERE note_id=n.id ORDER BY turn_id)),'[]') FROM notes n JOIN conversations c ON c.id=n.conversation_id WHERE NOT `+memory.NoteStalePredicate("n")+` AND trim(n.summary)<>'' ORDER BY n.conversation_id,n.id`)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var n curatorNote
		var topics, evidence string
		if err = rows.Scan(&n.SourceNoteID, &n.SourceNoteVersion, &n.ConversationID, &n.ConversationTitle, &topics, &n.Kind, &n.Summary, &evidence); err != nil {
			rows.Close()
			return s, err
		}
		if err = json.Unmarshal([]byte(topics), &n.TopicIDs); err != nil {
			rows.Close()
			return s, err
		}
		if err = json.Unmarshal([]byte(evidence), &n.EvidenceTurnIDs); err != nil {
			rows.Close()
			return s, err
		}
		if utf8.RuneCountInString(n.Summary) > 1000 || len(n.EvidenceTurnIDs) > 100 {
			s.Truncated = true
			continue
		}
		valid := len(n.EvidenceTurnIDs) > 0 && utf8.ValidString(n.Summary)
		for _, id := range n.EvidenceTurnIDs {
			if _, ok := s.Turns[id]; !ok {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		kept := make([]string, 0, len(n.TopicIDs))
		seen := map[string]bool{}
		for _, id := range n.TopicIDs {
			if title, ok := s.Topics[id]; ok && strings.TrimSpace(title) != "" && !seen[id] {
				kept = append(kept, id)
				seen[id] = true
			}
		}
		sort.Strings(kept)
		n.TopicIDs = kept
		if len(kept) > 0 {
			s.Notes = append(s.Notes, n)
		}
	}
	err = rows.Err()
	rows.Close()
	return s, err
}

func curatorReadSnapshot(ctx context.Context, db *sql.DB, conversationID string) (curatorSources, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return curatorSources{}, err
	}
	defer tx.Rollback()
	s, err := readCuratorSources(ctx, tx, conversationID)
	if err != nil {
		return s, err
	}
	if err = tx.Commit(); err != nil {
		return s, err
	}
	return s, nil
}

// BuildCuratorInput reads authoritative current notes in one snapshot, performs
// optional network recall outside it, then rejects any source change before use.
func BuildCuratorInput(ctx context.Context, db *sql.DB, conversationID, annotationVersion string, retriever semantic.SemanticRetriever) (CuratorInput, error) {
	s, err := curatorReadSnapshot(ctx, db, conversationID)
	if err != nil {
		return CuratorInput{}, err
	}
	if s.Revision != annotationVersion {
		return CuratorInput{}, errors.New("curator input sources changed")
	}
	manifest := curatorHash(s)
	target := map[string]bool{}
	others := map[string]bool{}
	texts := []string{}
	titles := []string{}
	for _, n := range s.Notes {
		if n.ConversationID == conversationID {
			for _, id := range n.TopicIDs {
				target[id] = true
			}
			texts = append(texts, n.Summary)
		} else {
			for _, id := range n.TopicIDs {
				others[id] = true
			}
		}
	}
	targetIDs := make([]string, 0, len(target))
	for id := range target {
		targetIDs = append(targetIDs, id)
		delete(others, id)
	}
	sort.Strings(targetIDs)
	for _, id := range targetIDs {
		titles = append(titles, s.Topics[id])
		texts = append(texts, s.Topics[id])
	}
	candidates := make([]topiccandidate.Topic, 0, len(others))
	for id := range others {
		candidates = append(candidates, topiccandidate.Topic{ID: id, Title: s.Topics[id]})
	}
	lexical := topiccandidate.Rank(texts, titles, candidates)
	status := "not_configured"
	var hits []semantic.SemanticHit
	if retriever != nil && len(targetIDs) > 0 && len(others) > 0 {
		ready, e := retriever.Ready(ctx)
		if e != nil {
			if ctx.Err() != nil {
				return CuratorInput{}, ctx.Err()
			}
			if semantic.IsProviderUnavailable(e) {
				status = "unavailable"
			} else {
				return CuratorInput{}, e
			}
		} else if !ready {
			status = "index_empty"
		} else {
			status = "ready"
			for _, id := range targetIDs[:min(8, len(targetIDs))] {
				h, e := retriever.Search(ctx, s.Topics[id], semantic.SearchOptions{Kinds: []string{"note", "turn"}, Limit: 200})
				if e != nil {
					if ctx.Err() != nil {
						return CuratorInput{}, ctx.Err()
					}
					if !semantic.IsProviderUnavailable(e) {
						return CuratorInput{}, e
					}
					status = "unavailable"
					hits = nil
					break
				}
				hits = append(hits, h...)
			}
		}
	}
	current, err := curatorReadSnapshot(ctx, db, conversationID)
	if err != nil {
		return CuratorInput{}, err
	}
	if curatorHash(current) != manifest {
		return CuratorInput{}, errors.New("curator input sources changed")
	}
	noteTopics := map[string][]string{}
	turnTopics := map[string]map[string]bool{}
	for _, n := range current.Notes {
		if n.ConversationID == conversationID {
			continue
		}
		noteTopics[n.SourceNoteID] = n.TopicIDs
		for _, tid := range n.EvidenceTurnIDs {
			if turnTopics[tid] == nil {
				turnTopics[tid] = map[string]bool{}
			}
			for _, topic := range n.TopicIDs {
				turnTopics[tid][topic] = true
			}
		}
	}
	scores := map[string]float64{}
	for _, hit := range hits {
		if math.IsNaN(hit.Score) || math.IsInf(hit.Score, 0) {
			return CuratorInput{}, errors.New("curator input invalid semantic score")
		}
		ids := []string{}
		switch hit.Kind {
		case "note":
			ids = noteTopics[hit.ArtifactID]
		case "turn":
			if turn, ok := current.Turns[hit.ArtifactID]; ok && turn.ConversationID != conversationID {
				for topic := range turnTopics[hit.ArtifactID] {
					ids = append(ids, topic)
				}
				ids = append(ids, turn.TopicIDs...)
			}
		}
		for _, id := range ids {
			if others[id] {
				if old, ok := scores[id]; !ok || hit.Score > old {
					scores[id] = hit.Score
				}
			}
		}
	}
	sem := make([]topiccandidate.RankedTopic, 0, len(scores))
	for id, score := range scores {
		sem = append(sem, topiccandidate.RankedTopic{Topic: topiccandidate.Topic{ID: id, Title: s.Topics[id]}, SemanticScore: score})
	}
	sort.Slice(sem, func(i, j int) bool {
		if sem[i].SemanticScore != sem[j].SemanticScore {
			return sem[i].SemanticScore > sem[j].SemanticScore
		}
		return sem[i].ID < sem[j].ID
	})
	for i := range sem {
		sem[i].SemanticRank = i + 1
	}
	shortlist := topiccandidate.Merge(lexical, sem, 60, 40)
	in := renderCuratorInput(current, conversationID, annotationVersion, targetIDs, shortlist)
	in.sourceManifest = manifest
	// The fingerprint covers the exact transmitted fields and selected source
	// content/revisions, excluding diagnostics such as semantic readiness.
	selectedTurns := map[string]curatorTurn{}
	for _, id := range in.AllowedEvidenceTurnIDs {
		selectedTurns[id] = current.Turns[id]
	}
	in.SourceFingerprint = curatorHash(struct {
		Input CuratorInput
		Turns map[string]curatorTurn
	}{in, selectedTurns})
	in.SemanticStatus = status
	payload, err := json.Marshal(in)
	if err != nil {
		return CuratorInput{}, err
	}
	if len(payload) > maxCuratorInputBytes {
		return CuratorInput{}, errors.New("curator input exceeds 2 MiB")
	}
	return in, nil
}

func renderCuratorInput(s curatorSources, conversationID, version string, targetIDs []string, shortlist []topiccandidate.RankedTopic) CuratorInput {
	in := CuratorInput{Version: "curator-input-v1", ConversationID: conversationID, AnnotationVersion: version, Truncated: s.Truncated, TargetTopics: []CuratorTopic{}, OtherTopics: []CuratorTopic{}, TargetEvidence: []CuratorEvidence{}, OtherEvidence: []CuratorEvidence{}, AllowedEvidenceTurnIDs: []string{}}
	targets := map[string]bool{}
	selected := map[string]bool{}
	for _, id := range targetIDs {
		targets[id] = true
	}
	for _, v := range shortlist {
		selected[v.ID] = true
	}
	targetNotes := []curatorNote{}
	otherNotes := []curatorNote{}
	for _, n := range s.Notes {
		if n.ConversationID == conversationID {
			targetNotes = append(targetNotes, n)
		} else {
			for _, id := range n.TopicIDs {
				if selected[id] {
					otherNotes = append(otherNotes, n)
					break
				}
			}
		}
	}
	if len(targetNotes) == 0 || len(shortlist) == 0 {
		return in
	}
	if len(targetNotes) > 200 {
		in.Truncated = true
		targetNotes = targetNotes[:200]
	}
	keptOther := []curatorNote{}
	used := map[string]bool{}
	// Guarantee evidence for each selected topic before adding more rows.
	for _, v := range shortlist {
		for _, n := range otherNotes {
			if containsCuratorID(n.TopicIDs, v.ID) {
				if !used[n.SourceNoteID] {
					keptOther = append(keptOther, n)
					used[n.SourceNoteID] = true
				}
				break
			}
		}
	}
	queues := map[string][]curatorNote{}
	for _, v := range shortlist {
		for _, n := range otherNotes {
			if !used[n.SourceNoteID] && containsCuratorID(n.TopicIDs, v.ID) {
				queues[v.ID] = append(queues[v.ID], n)
			}
		}
	}
	for round := 0; len(keptOther) < 120; round++ {
		added := false
		for _, v := range shortlist {
			q := queues[v.ID]
			if round < len(q) {
				n := q[round]
				if !used[n.SourceNoteID] && len(keptOther) < 120 {
					keptOther = append(keptOther, n)
					used[n.SourceNoteID] = true
					added = true
				}
			}
		}
		if !added {
			break
		}
	}
	if len(keptOther) < len(otherNotes) {
		in.Truncated = true
	}
	appendEvidence := func(notes []curatorNote, dest *[]CuratorEvidence, topics map[string]bool) {
		for _, n := range notes {
			ev := n.CuratorEvidence
			ev.TopicIDs = []string{}
			for _, id := range n.TopicIDs {
				if topics[id] {
					ev.TopicIDs = append(ev.TopicIDs, id)
				}
			}
			*dest = append(*dest, ev)
		}
	}
	appendEvidence(targetNotes, &in.TargetEvidence, targets)
	appendEvidence(keptOther, &in.OtherEvidence, selected)
	makeTopic := func(id string, notes []curatorNote) CuratorTopic {
		t := CuratorTopic{ID: id, Title: s.Topics[id], ConversationIDs: []string{}, ConversationTitles: []string{}}
		convs := map[string]string{}
		for _, n := range notes {
			if !containsCuratorID(n.TopicIDs, id) {
				continue
			}
			convs[n.ConversationID] = n.ConversationTitle
			for _, tid := range n.EvidenceTurnIDs {
				tm := s.Turns[tid].MentionedAt
				if tm != nil {
					if t.EarliestMentionedAt == nil || tm.Before(*t.EarliestMentionedAt) {
						t.EarliestMentionedAt = tm
					}
					if t.LatestMentionedAt == nil || tm.After(*t.LatestMentionedAt) {
						t.LatestMentionedAt = tm
					}
				}
			}
		}
		for cid := range convs {
			t.ConversationIDs = append(t.ConversationIDs, cid)
		}
		sort.Strings(t.ConversationIDs)
		for _, cid := range t.ConversationIDs {
			t.ConversationTitles = append(t.ConversationTitles, convs[cid])
		}
		return t
	}
	for _, id := range targetIDs {
		t := makeTopic(id, targetNotes)
		if len(t.ConversationIDs) > 0 {
			in.TargetTopics = append(in.TargetTopics, t)
		}
	}
	for _, v := range shortlist {
		t := makeTopic(v.ID, keptOther)
		if len(t.ConversationIDs) > 0 {
			t.LexicalRank = v.LexicalRank
			t.SemanticRank = v.SemanticRank
			in.OtherTopics = append(in.OtherTopics, t)
		}
	}
	allowed := map[string]bool{}
	for _, ev := range append(append([]CuratorEvidence{}, in.TargetEvidence...), in.OtherEvidence...) {
		for _, id := range ev.EvidenceTurnIDs {
			allowed[id] = true
		}
	}
	for id := range allowed {
		in.AllowedEvidenceTurnIDs = append(in.AllowedEvidenceTurnIDs, id)
	}
	sort.Strings(in.AllowedEvidenceTurnIDs)
	return in
}
func containsCuratorID(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
