package contextbrief

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"recordingmcp/internal/memory"
	"recordingmcp/internal/memorylink"
)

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
func snapshotSources(ctx context.Context, tx *sql.Tx, r Result) ([]SourceRef, error) {
	sources := []SourceRef{}
	selected := make(map[string]Entry)
	for _, e := range Entries(r) {
		selected[e.ID] = e
	}
	turnIDs := make([]string, 0, len(r.Evidence))
	for _, ev := range r.Evidence {
		version := sha256.Sum256(mustJSON(ev))
		sources = append(sources, SourceRef{Kind: "turn", SourceID: ev.TurnID, SourceVersion: ev.SourceAttachmentID + "@" + ev.TranscriptRevision + "#" + hex.EncodeToString(version[:]), ConversationID: ev.ConversationID})
		turnIDs = append(turnIDs, ev.TurnID)
	}
	notes, err := memory.BriefCitingNotes(ctx, tx, turnIDs)
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		if entry, ok := selected["note:"+shortHash(n.ID)]; ok {
			version := sha256.Sum256(mustJSON(entry))
			sources = append(sources, SourceRef{Kind: "note", SourceID: n.ID, SourceVersion: n.Version + "#" + hex.EncodeToString(version[:]), ConversationID: n.ConversationID})
		}
	}
	highlights, err := memory.BriefCitingHighlights(ctx, tx, turnIDs)
	if err != nil {
		return nil, err
	}
	for _, h := range highlights {
		if entry, ok := selected["highlight:"+shortHash(h.ID)]; ok {
			version := sha256.Sum256(mustJSON(entry))
			sources = append(sources, SourceRef{Kind: "highlight", SourceID: h.ID, SourceVersion: fmt.Sprint(h.Version) + "#" + hex.EncodeToString(version[:]), ConversationID: h.ConversationID})
		}
	}
	links, err := memorylink.BriefLinkSources(ctx, tx, turnIDs)
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		if _, ok := selected["link:"+shortHash(l.ID)]; ok {
			sum := sha256.Sum256([]byte(strings.Join([]string{l.Status, l.Reason, l.EvidenceTurnIDsJSON, fmt.Sprint(l.Confidence)}, "\x00")))
			sources = append(sources, SourceRef{Kind: "link", SourceID: l.ID, SourceVersion: hex.EncodeToString(sum[:])[:16]})
		}
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].Kind != sources[j].Kind {
			return sources[i].Kind < sources[j].Kind
		}
		return sources[i].SourceID < sources[j].SourceID
	})
	return sources, nil
}
