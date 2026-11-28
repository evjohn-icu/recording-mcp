package contextbrief

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

type Queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
type SourceRef struct {
	Kind           string `json:"kind"`
	SourceID       string `json:"source_id"`
	SourceVersion  string `json:"source_version"`
	ConversationID string `json:"conversation_id"`
}
type Snapshot struct {
	Result  Result
	Sources []SourceRef
}

func (s Snapshot) Fingerprint() string {
	refs := append([]SourceRef(nil), s.Sources...)
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Kind != refs[j].Kind {
			return refs[i].Kind < refs[j].Kind
		}
		return refs[i].SourceID < refs[j].SourceID
	})
	h := sha256.New()
	for _, r := range refs {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00\n", r.Kind, r.SourceID, r.SourceVersion, r.ConversationID)
	}
	return hex.EncodeToString(h.Sum(nil))
}
func NormalizeRequest(r Request) (Request, error) {
	r = canonicalRequest(r)
	if err := validate(r); err != nil {
		return Request{}, err
	}
	if r.MaxItems == 0 {
		r.MaxItems = 40
	}
	if r.MaxEvidence == 0 {
		r.MaxEvidence = 80
	}
	if r.MaxBytes == 0 {
		r.MaxBytes = 65536
	}
	if err := validateBudgets(r); err != nil {
		return Request{}, err
	}
	return r, nil
}
func Entries(r Result) []Entry {
	out := make([]Entry, 0, len(r.Sections.Background)+len(r.Sections.PreviousDiscussions)+len(r.Sections.FollowUpCandidates)+len(r.Sections.ChangesConflicts)+len(r.Sections.Unknowns))
	out = append(out, r.Sections.Background...)
	out = append(out, r.Sections.PreviousDiscussions...)
	out = append(out, r.Sections.FollowUpCandidates...)
	out = append(out, r.Sections.ChangesConflicts...)
	return append(out, r.Sections.Unknowns...)
}
func snapshotSources(ctx context.Context, q Queryer, r Result) ([]SourceRef, error) {
	sources := []SourceRef{}
	selected := make(map[string]Entry)
	for _, e := range Entries(r) {
		selected[e.ID] = e
	}
	turnIDs := make([]any, 0, len(r.Evidence))
	for _, ev := range r.Evidence {
		version := sha256.Sum256(mustJSON(ev))
		sources = append(sources, SourceRef{Kind: "turn", SourceID: ev.TurnID, SourceVersion: ev.SourceAttachmentID + "@" + ev.TranscriptRevision + "#" + hex.EncodeToString(version[:]), ConversationID: ev.ConversationID})
		turnIDs = append(turnIDs, ev.TurnID)
	}
	inClause := placeholdersOrNull(len(turnIDs))
	rows, err := q.QueryContext(ctx, `SELECT id,annotation_version,conversation_id FROM notes WHERE EXISTS(SELECT 1 FROM note_evidence ne WHERE ne.note_id=notes.id AND ne.turn_id IN (`+inClause+`)) ORDER BY id`, turnIDs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, v, c string
		if err = rows.Scan(&id, &v, &c); err != nil {
			rows.Close()
			return nil, err
		}
		if entry, ok := selected["note:"+shortHash(id)]; ok {
			version := sha256.Sum256(mustJSON(entry))
			sources = append(sources, SourceRef{Kind: "note", SourceID: id, SourceVersion: v + "#" + hex.EncodeToString(version[:]), ConversationID: c})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = q.QueryContext(ctx, `SELECT id,version,conversation_id FROM memory_highlights WHERE EXISTS(SELECT 1 FROM attachment_turns at WHERE at.attachment_id=memory_highlights.source_attachment_id AND at.turn_id IN (`+inClause+`)) ORDER BY id`, turnIDs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, c string
		var v int64
		if err = rows.Scan(&id, &v, &c); err != nil {
			rows.Close()
			return nil, err
		}
		if entry, ok := selected["highlight:"+shortHash(id)]; ok {
			version := sha256.Sum256(mustJSON(entry))
			sources = append(sources, SourceRef{Kind: "highlight", SourceID: id, SourceVersion: fmt.Sprint(v) + "#" + hex.EncodeToString(version[:]), ConversationID: c})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = q.QueryContext(ctx, `SELECT id,status,reason,evidence_turn_ids_json,confidence FROM memory_links WHERE EXISTS(SELECT 1 FROM json_each(memory_links.evidence_turn_ids_json) e WHERE e.value IN (`+inClause+`)) ORDER BY id`, turnIDs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, status, reason, evidence string
		var confidence float64
		if err = rows.Scan(&id, &status, &reason, &evidence, &confidence); err != nil {
			rows.Close()
			return nil, err
		}
		if _, ok := selected["link:"+shortHash(id)]; ok {
			sum := sha256.Sum256([]byte(strings.Join([]string{status, reason, evidence, fmt.Sprint(confidence)}, "\x00")))
			sources = append(sources, SourceRef{Kind: "link", SourceID: id, SourceVersion: hex.EncodeToString(sum[:])[:16]})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].Kind != sources[j].Kind {
			return sources[i].Kind < sources[j].Kind
		}
		return sources[i].SourceID < sources[j].SourceID
	})
	return sources, nil
}
