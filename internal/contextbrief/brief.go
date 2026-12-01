// Package contextbrief builds a deterministic, explicitly scoped brief from
// current local transcript evidence. It does not call a model or persist text.
package contextbrief

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"recordingmcp/internal/memory"
	"recordingmcp/internal/memorylink"
	"recordingmcp/internal/projection"
)

type Scope struct {
	Kind            string   `json:"kind"`
	PersonIDs       []string `json:"person_ids,omitempty"`
	TopicIDs        []string `json:"topic_ids,omitempty"`
	ConversationIDs []string `json:"conversation_ids,omitempty"`
}
type Request struct {
	Scope         Scope      `json:"scope"`
	StartedAfter  *time.Time `json:"started_after,omitempty"`
	StartedBefore *time.Time `json:"started_before,omitempty"`
	MaxItems      int        `json:"max_items,omitempty"`
	MaxEvidence   int        `json:"max_evidence,omitempty"`
	MaxBytes      int        `json:"max_bytes,omitempty"`
}
type Entry struct {
	ID             string   `json:"id"`
	Text           string   `json:"text"`
	EvidenceIDs    []string `json:"evidence_ids"`
	SourceState    string   `json:"source_state"`
	AssertionState string   `json:"assertion_state"`
	Provenance     string   `json:"provenance,omitempty"`
	SourceVersion  string   `json:"source_version,omitempty"`
	TextTruncated  bool     `json:"text_truncated,omitempty"`
}
type Sections struct {
	Background          []Entry `json:"background"`
	PreviousDiscussions []Entry `json:"previous_discussions"`
	FollowUpCandidates  []Entry `json:"follow_up_candidates"`
	ChangesConflicts    []Entry `json:"changes_conflicts"`
	Unknowns            []Entry `json:"unknowns"`
}
type Evidence struct {
	ID                 string     `json:"id"`
	TurnID             string     `json:"turn_id"`
	ConversationID     string     `json:"conversation_id"`
	RecordingID        string     `json:"recording_id"`
	SourceAttachmentID string     `json:"source_attachment_id,omitempty"`
	TranscriptRevision string     `json:"transcript_revision,omitempty"`
	GlobalStartMS      *int64     `json:"global_start_ms,omitempty"`
	GlobalEndMS        *int64     `json:"global_end_ms,omitempty"`
	TopicIDs           []string   `json:"topic_ids"`
	PersonIDs          []string   `json:"person_ids"`
	Text               string     `json:"text"`
	TextTruncated      bool       `json:"text_truncated,omitempty"`
	StartedAt          *time.Time `json:"started_at"`
	SourceState        string     `json:"source_state"`
	Provenance         string     `json:"provenance"`
}
type Gap struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}
type Coverage struct {
	EligibleTurns int `json:"eligible_turns"`
	SelectedTurns int `json:"selected_turns"`
	SelectedNotes int `json:"selected_notes"`
	OmittedTurns  int `json:"omitted_turns"`
	OmittedNotes  int `json:"omitted_notes"`
	OmittedItems  int `json:"omitted_items"`
}
type Result struct {
	ContractVersion string     `json:"contract_version"`
	SnapshotID      string     `json:"snapshot_id"`
	Scope           Scope      `json:"scope"`
	Sections        Sections   `json:"sections"`
	Evidence        []Evidence `json:"evidence"`
	Coverage        Coverage   `json:"coverage"`
	Gaps            []Gap      `json:"gaps"`
	Truncated       bool       `json:"truncated"`
	Degraded        bool       `json:"degraded"`
}

// Build reads one SQLite snapshot and applies scope as a hard filter. Person
// scopes require confirmed identity bindings; project scopes union explicit
// topic and conversation selectors.
func Build(ctx context.Context, store *memory.Store, req Request) (Result, error) {
	if store == nil {
		return Result{}, errors.New("context brief: store required")
	}
	tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	snap, err := BuildSnapshot(ctx, tx, req)
	if err != nil {
		return Result{}, err
	}
	if err = tx.Commit(); err != nil {
		return Result{}, err
	}
	return snap.Result, nil
}

func BuildSnapshot(ctx context.Context, tx *sql.Tx, req Request) (Snapshot, error) {
	if tx == nil {
		return Snapshot{}, errors.New("context brief: snapshot requires a transaction")
	}
	var err error
	req, err = NormalizeRequest(req)
	if err != nil {
		return Snapshot{}, err
	}
	scope := memory.BriefScope(req.Scope)
	all, sourceCapped, err := memory.BriefTurns(ctx, tx, scope)
	if err != nil {
		return Snapshot{}, err
	}
	filtered := all[:0]
	unknownTimeExcluded := 0
	selectedByTurn := map[string]Evidence{}
	for _, x := range all {
		if !memory.BriefScopeMatches(scope, x) {
			continue
		}
		var st *time.Time
		if x.StartedAt.Valid {
			if t, e := time.Parse(time.RFC3339Nano, x.StartedAt.String); e == nil {
				st = &t
			}
		}
		if (req.StartedAfter != nil || req.StartedBefore != nil) && st == nil {
			unknownTimeExcluded++
			continue
		}
		if (req.StartedAfter != nil || req.StartedBefore != nil) && (req.StartedAfter != nil && st.Before(*req.StartedAfter) || req.StartedBefore != nil && st.After(*req.StartedBefore)) {
			continue
		}
		filtered = append(filtered, x)
	}
	all = filtered
	res := Result{ContractVersion: "context-brief/0.1", Scope: req.Scope, Sections: Sections{[]Entry{}, []Entry{}, []Entry{}, []Entry{}, []Entry{}}, Evidence: []Evidence{}, Gaps: []Gap{}}
	if sourceCapped {
		res.Truncated = true
		res.Gaps = append(res.Gaps, Gap{"source_scan_cap", "source scan reached the deterministic 5000 turn safety cap"})
	}
	res.Coverage.EligibleTurns = len(all)
	if unknownTimeExcluded > 0 {
		res.Gaps = append(res.Gaps, Gap{"unknown_time_excluded", fmt.Sprintf("%d in-scope turns had unknown recording start time and were excluded by the requested bounds", unknownTimeExcluded)})
	}
	if len(all) > req.MaxEvidence {
		all = all[:req.MaxEvidence]
		res.Truncated = true
		res.Gaps = append(res.Gaps, Gap{"evidence_budget", "evidence item limit reached"})
	}
	for _, x := range all {
		started := parseDate(x.StartedAt)
		eid := "ev:" + shortHash(x.ID)
		var startMS, endMS *int64
		if x.GlobalStartMS.Valid {
			v := x.GlobalStartMS.Int64
			startMS = &v
		}
		if x.GlobalEndMS.Valid {
			v := x.GlobalEndMS.Int64
			endMS = &v
		}
		ev := Evidence{ID: eid, TurnID: x.ID, ConversationID: x.ConversationID, RecordingID: x.RecordingID, SourceAttachmentID: x.SourceAttachmentID, TranscriptRevision: x.TranscriptRevision, GlobalStartMS: startMS, GlobalEndMS: endMS, TopicIDs: x.TopicIDs, PersonIDs: x.PersonIDs, Text: x.Text, StartedAt: started, SourceState: "current", Provenance: "transcript_turn"}
		res.Evidence = append(res.Evidence, ev)
		selectedByTurn[x.ID] = ev
		e := Entry{ID: "entry:" + shortHash(x.ID), Text: x.Text, EvidenceIDs: []string{eid}, SourceState: "current", AssertionState: "unverified", Provenance: "transcript_turn"}
		if strings.TrimSpace(x.Text) == "" {
			res.Sections.Unknowns = append(res.Sections.Unknowns, e)
		} else {
			res.Sections.Background = append(res.Sections.Background, e)
		}
	}
	// Current user-authored follow-up/question highlights are surfaced only
	// when their exact source turn survived the same hard scope filters.
	selectedTurnIDs := sortedTurnIDs(selectedByTurn)
	selectedAttachmentIDs := selectedAttachments(selectedByTurn)
	hRows, err := memory.BriefFollowUpHighlights(ctx, tx, selectedAttachmentIDs)
	if err == nil {
		for _, h := range hRows {
			var relevant []Evidence
			if h.AnchorKind == "turn" && h.TurnID != "" {
				if ev, ok := selectedByTurn[h.TurnID]; ok && ev.SourceAttachmentID == h.AttachmentID && ev.TranscriptRevision == h.TranscriptRevision {
					relevant = append(relevant, ev)
				} else {
					continue
				}
			} else {
				turnIDs, known, e := memory.BriefHighlightOverlapTurns(ctx, tx, h)
				if e != nil {
					return Snapshot{}, e
				}
				if !known {
					continue
				}
				allRelevant := true
				for _, tid := range turnIDs {
					ev, ok := selectedByTurn[tid]
					if !ok || ev.SourceAttachmentID != h.AttachmentID || ev.TranscriptRevision != h.TranscriptRevision {
						allRelevant = false
						break
					}
					relevant = append(relevant, ev)
				}
				if !allRelevant {
					continue
				}
			}
			if len(relevant) == 0 {
				continue
			}
			body := strings.TrimSpace(h.Note)
			if body == "" {
				continue
			}
			refs := make([]string, 0, len(relevant))
			for _, ev := range relevant {
				refs = append(refs, ev.ID)
			}
			entry := Entry{ID: "highlight:" + shortHash(h.ID), Text: body, EvidenceIDs: refs, SourceState: "current", AssertionState: "proposed", Provenance: "user_authored_highlight:" + h.Tag, SourceVersion: strconv.FormatInt(h.Version, 10)}
			res.Sections.FollowUpCandidates = append(res.Sections.FollowUpCandidates, entry)
			res.Coverage.SelectedNotes++
		}
	} else if !strings.Contains(err.Error(), "no such table") {
		return Snapshot{}, err
	}
	// A current note is emitted only when every cited turn survived current
	// source filtering, ambient filtering, and the explicit request scope.
	nRows, err := memory.BriefScopedNotes(ctx, tx, selectedTurnIDs)
	if err != nil {
		return Snapshot{}, err
	}
	for _, n := range nRows {
		evidenceTurns, e := memory.BriefNoteEvidenceTurns(ctx, tx, n.ID)
		if e != nil {
			return Snapshot{}, e
		}
		var refs []string
		valid := true
		for _, tid := range evidenceTurns {
			ev, ok := selectedByTurn[tid]
			if !ok {
				valid = false
				continue
			}
			refs = append(refs, ev.ID)
		}
		if !valid || len(refs) == 0 {
			continue
		}
		var topicIDs []string
		if e := json.Unmarshal([]byte(n.TopicIDsJSON), &topicIDs); e != nil {
			return Snapshot{}, e
		}
		var primaryStart *int64
		if len(evidenceTurns) > 0 {
			if ev, ok := selectedByTurn[evidenceTurns[0]]; ok {
				primaryStart = ev.GlobalStartMS
			}
		}
		projectedNote, projected := projection.ProjectNote(projection.NoteInput{ID: n.ID, ConversationID: n.ConversationID, Kind: n.Kind, Summary: n.Summary, TopicIDs: topicIDs, EvidenceTurnIDs: evidenceTurns, PrimaryStartMS: primaryStart})
		entry := Entry{ID: "note:" + shortHash(n.ID), Text: n.Summary, EvidenceIDs: refs, SourceState: "current", AssertionState: "unverified", Provenance: "inferred_note:" + n.Kind, SourceVersion: n.AnnotationVersion}
		if projected && projectedNote.Status == projection.StatusProposed {
			entry.AssertionState = "proposed"
		}
		switch n.Kind {
		case "request", "intention", "constraint":
			if projected {
				res.Sections.FollowUpCandidates = append(res.Sections.FollowUpCandidates, entry)
			} else {
				res.Sections.Unknowns = append(res.Sections.Unknowns, entry)
			}
		case "observation":
			if projected {
				res.Sections.PreviousDiscussions = append(res.Sections.PreviousDiscussions, entry)
			} else {
				res.Sections.Unknowns = append(res.Sections.Unknowns, entry)
			}
		case "suggestion":
			res.Sections.Unknowns = append(res.Sections.Unknowns, entry)
		default:
			res.Sections.Unknowns = append(res.Sections.Unknowns, entry)
		}
		res.Coverage.SelectedNotes++
	}
	// Existing contradiction links are retained as hints, with no attempt to
	// decide which side is true. Rejected links are excluded.
	lRows, lErr := memorylink.BriefContradictionHints(ctx, tx, selectedTurnIDs)
	if lErr == nil {
		for _, l := range lRows {
			turnIDs, e := memorylink.ParseEvidenceTurnIDs(l.EvidenceTurnIDsJSON)
			if e != nil {
				return Snapshot{}, e
			}
			refs := []string{}
			valid := len(turnIDs) > 0
			for _, tid := range turnIDs {
				ev, ok := selectedByTurn[tid]
				if !ok {
					valid = false
					break
				}
				refs = append(refs, ev.ID)
			}
			if !valid {
				continue
			}
			txt := strings.TrimSpace(l.Reason)
			if txt == "" {
				txt = "Stored contradiction hint; both sides remain unresolved."
			}
			res.Sections.ChangesConflicts = append(res.Sections.ChangesConflicts, Entry{ID: "link:" + shortHash(l.ID), Text: txt, EvidenceIDs: refs, SourceState: "current", AssertionState: "unverified", Provenance: "existing_conflict_hint:" + l.Status})
			res.Coverage.SelectedNotes++
		}
	} else if !strings.Contains(lErr.Error(), "no such table") {
		return Snapshot{}, lErr
	}
	res.Coverage.SelectedTurns = len(res.Evidence)
	res.Coverage.OmittedTurns = res.Coverage.EligibleTurns - res.Coverage.SelectedTurns
	if res.Coverage.OmittedTurns > 0 {
		res.Truncated = true
		res.Gaps = append(res.Gaps, Gap{"scope_or_budget", "some eligible turns were omitted"})
	}
	if omitted, omittedNotes := trimByItems(&res.Sections, req.MaxItems); omitted > 0 {
		res.Truncated = true
		res.Coverage.OmittedItems += omitted
		res.Coverage.OmittedNotes += omittedNotes
	}
	res.Evidence = pruneEvidence(res.Evidence, res.Sections)
	for {
		res.Coverage.SelectedTurns = len(res.Evidence)
		res.Coverage.OmittedTurns = res.Coverage.EligibleTurns - res.Coverage.SelectedTurns
		res.Coverage.SelectedNotes = countNotes(res.Sections)
		addEmptySectionGaps(&res)
		res.SnapshotID = ""
		h := sha256.Sum256(mustJSON(struct {
			Template string  `json:"template"`
			Request  Request `json:"request"`
			Result   Result  `json:"result"`
		}{"context-brief/0.1", req, res}))
		res.SnapshotID = hex.EncodeToString(h[:])
		if len(mustJSON(res))+1 <= req.MaxBytes {
			sources, err := snapshotSources(ctx, tx, res)
			if err != nil {
				return Snapshot{}, err
			}
			return Snapshot{Result: res, Sources: sources}, nil
		}
		res.Truncated = true
		res.Gaps = appendUniqueGap(res.Gaps, Gap{"byte_budget", "output limited by byte budget"})
		if shortenLongestText(&res) {
			continue
		}
		if hasEntries(res.Sections) {
			wasNote := popEntry(&res.Sections)
			res.Coverage.OmittedItems++
			if wasNote > 0 {
				res.Coverage.OmittedNotes++
			}
			res.Evidence = pruneEvidence(res.Evidence, res.Sections)
			continue
		}
		if len(res.Evidence) > 0 {
			res.Evidence = res.Evidence[:len(res.Evidence)-1]
			continue
		}
		return Snapshot{}, fmt.Errorf("context brief: max_bytes too small for response skeleton")
	}
}

func entriesWithEvidence(entries []Entry, evidence []Evidence) []Entry {
	ids := map[string]bool{}
	for _, e := range evidence {
		ids[e.ID] = true
	}
	out := entries[:0]
	for _, e := range entries {
		valid := len(e.EvidenceIDs) > 0
		for _, id := range e.EvidenceIDs {
			valid = valid && ids[id]
		}
		if valid {
			out = append(out, e)
		}
	}
	return out
}

func sortedTurnIDs(m map[string]Evidence) []string {
	out := make([]string, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
func selectedAttachments(m map[string]Evidence) []string {
	set := map[string]bool{}
	for _, ev := range m {
		if ev.SourceAttachmentID != "" {
			set[ev.SourceAttachmentID] = true
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
func placeholdersOrNull(n int) string {
	if n == 0 {
		return "NULL"
	}
	return placeholders(n)
}
func stringsToAny(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

func shortenLongestText(r *Result) bool {
	type candidate struct {
		text      *string
		truncated *bool
	}
	cs := []candidate{}
	for i := range r.Evidence {
		cs = append(cs, candidate{&r.Evidence[i].Text, &r.Evidence[i].TextTruncated})
	}
	for _, p := range []*[]Entry{&r.Sections.Background, &r.Sections.PreviousDiscussions, &r.Sections.FollowUpCandidates, &r.Sections.ChangesConflicts, &r.Sections.Unknowns} {
		for i := range *p {
			cs = append(cs, candidate{&(*p)[i].Text, &(*p)[i].TextTruncated})
		}
	}
	best := -1
	for i, c := range cs {
		if best < 0 || len(*c.text) > len(*cs[best].text) {
			best = i
		}
	}
	if best < 0 || len(*cs[best].text) <= 128 {
		return false
	}
	c := cs[best]
	*c.text = truncateUTF8(*c.text, len(*c.text)/2)
	*c.truncated = true
	return true
}
func truncateUTF8(s string, target int) string {
	for len(s) > target {
		_, size := utf8.DecodeLastRuneInString(s)
		if size < 1 {
			break
		}
		s = s[:len(s)-size]
	}
	return strings.TrimSpace(s)
}

func trimByItems(s *Sections, max int) (int, int) {
	sections := []*[]Entry{&s.Background, &s.PreviousDiscussions, &s.FollowUpCandidates, &s.ChangesConflicts, &s.Unknowns}
	remaining := max
	omitted, notes := 0, 0
	for _, p := range sections {
		if remaining <= 0 {
			for _, e := range *p {
				omitted++
				if e.Provenance != "transcript_turn" {
					notes++
				}
			}
			*p = []Entry{}
			continue
		}
		if len(*p) > remaining {
			for _, e := range (*p)[remaining:] {
				omitted++
				if e.Provenance != "transcript_turn" {
					notes++
				}
			}
			*p = (*p)[:remaining]
		}
		remaining -= len(*p)
	}
	return omitted, notes
}
func popEntry(s *Sections) int {
	for _, p := range []*[]Entry{&s.Unknowns, &s.ChangesConflicts, &s.FollowUpCandidates, &s.PreviousDiscussions, &s.Background} {
		if len(*p) > 0 {
			e := (*p)[len(*p)-1]
			*p = (*p)[:len(*p)-1]
			if e.Provenance != "transcript_turn" {
				return 1
			}
			return 0
		}
	}
	return 0
}
func hasEntries(s Sections) bool {
	return len(s.Background)+len(s.PreviousDiscussions)+len(s.FollowUpCandidates)+len(s.ChangesConflicts)+len(s.Unknowns) > 0
}
func countNotes(s Sections) int {
	n := 0
	for _, a := range [][]Entry{s.Background, s.PreviousDiscussions, s.FollowUpCandidates, s.ChangesConflicts, s.Unknowns} {
		for _, e := range a {
			if e.Provenance != "transcript_turn" {
				n++
			}
		}
	}
	return n
}
func addEmptySectionGaps(r *Result) {
	for _, x := range []struct {
		name  string
		items []Entry
	}{{"background", r.Sections.Background}, {"previous_discussions", r.Sections.PreviousDiscussions}, {"follow_up_candidates", r.Sections.FollowUpCandidates}, {"changes_conflicts", r.Sections.ChangesConflicts}, {"unknowns", r.Sections.Unknowns}} {
		if len(x.items) == 0 {
			r.Gaps = appendUniqueGap(r.Gaps, Gap{"empty_section", x.name + " has no current in-scope evidence"})
		}
	}
}
func validate(r Request) error {
	if r.Scope.Kind != "person" && r.Scope.Kind != "project" && r.Scope.Kind != "topic" && r.Scope.Kind != "conversation" {
		return errors.New("context brief: explicit scope kind required")
	}
	switch r.Scope.Kind {
	case "person":
		if len(r.Scope.TopicIDs)+len(r.Scope.ConversationIDs) > 0 {
			return errors.New("person scope only accepts person_ids")
		}
	case "topic":
		if len(r.Scope.TopicIDs) == 0 || len(r.Scope.PersonIDs)+len(r.Scope.ConversationIDs) > 0 {
			return errors.New("topic scope only accepts topic_ids")
		}
	case "conversation":
		if len(r.Scope.ConversationIDs) == 0 || len(r.Scope.PersonIDs)+len(r.Scope.TopicIDs) > 0 {
			return errors.New("conversation scope only accepts conversation_ids")
		}
	}
	n := len(r.Scope.PersonIDs) + len(r.Scope.TopicIDs) + len(r.Scope.ConversationIDs)
	if n == 0 {
		return errors.New("context brief: explicit scope ids required")
	}
	if r.Scope.Kind == "person" && len(r.Scope.PersonIDs) == 0 || r.Scope.Kind == "project" && (len(r.Scope.TopicIDs)+len(r.Scope.ConversationIDs) == 0 || len(r.Scope.PersonIDs) > 0) {
		return errors.New("context brief: scope ids do not match kind")
	}
	if r.StartedAfter != nil && r.StartedBefore != nil && r.StartedAfter.After(*r.StartedBefore) {
		return errors.New("context brief: invalid time range")
	}
	for _, ids := range [][]string{r.Scope.PersonIDs, r.Scope.TopicIDs, r.Scope.ConversationIDs} {
		if len(ids) > 100 {
			return errors.New("context brief: at most 100 ids per scope selector")
		}
		for _, id := range ids {
			if strings.TrimSpace(id) == "" || len(id) > 256 {
				return errors.New("context brief: invalid scope id")
			}
		}
	}
	return nil
}
func validateBudgets(r Request) error {
	if r.MaxItems < 1 || r.MaxItems > 200 || r.MaxEvidence < 1 || r.MaxEvidence > 400 || r.MaxBytes < 256 || r.MaxBytes > 262144 {
		return errors.New("context brief: budgets exceed supported limits")
	}
	return nil
}
func canonicalRequest(r Request) Request {
	r.Scope.PersonIDs = sortedUnique(r.Scope.PersonIDs)
	r.Scope.TopicIDs = sortedUnique(r.Scope.TopicIDs)
	r.Scope.ConversationIDs = sortedUnique(r.Scope.ConversationIDs)
	if r.StartedAfter != nil {
		t := r.StartedAfter.UTC()
		r.StartedAfter = &t
	}
	if r.StartedBefore != nil {
		t := r.StartedBefore.UTC()
		r.StartedBefore = &t
	}
	return r
}
func sortedUnique(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	n := 0
	for _, v := range out {
		if n == 0 || out[n-1] != v {
			out[n] = v
			n++
		}
	}
	return out[:n]
}
func placeholders(n int) string {
	p := make([]string, n)
	for i := range p {
		p[i] = "?"
	}
	return strings.Join(p, ",")
}
func parseDate(s sql.NullString) *time.Time {
	if !s.Valid {
		return nil
	}
	t, e := time.Parse(time.RFC3339Nano, s.String)
	if e != nil {
		return nil
	}
	return &t
}
func shortHash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:10]) }
func mustJSON(v any) []byte     { b, _ := json.Marshal(v); return b }
func appendUniqueGap(a []Gap, g Gap) []Gap {
	for _, x := range a {
		if x.Kind == g.Kind && x.Detail == g.Detail {
			return a
		}
	}
	return append(a, g)
}
func pruneEvidence(e []Evidence, s Sections) []Evidence {
	used := map[string]bool{}
	for _, a := range append(append(append(append(s.Background, s.PreviousDiscussions...), s.FollowUpCandidates...), s.ChangesConflicts...), s.Unknowns...) {
		for _, id := range a.EvidenceIDs {
			used[id] = true
		}
	}
	out := e[:0]
	for _, x := range e {
		if used[x.ID] {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TurnID < out[j].TurnID })
	return out
}
