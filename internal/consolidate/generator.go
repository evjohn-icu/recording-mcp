package consolidate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/generate"
)

type SummaryDraft struct {
	Text             string   `json:"text"`
	EvidenceEntryIDs []string `json:"evidence_entry_ids"`
}
type Generator interface {
	Summarize(context.Context, string, []string) ([]SummaryDraft, string, error)
}
type Synthetic struct{}

func (Synthetic) Summarize(_ context.Context, state string, ids []string) ([]SummaryDraft, string, error) {
	texts := make(map[string]string)
	conversations := make(map[string]string)
	for _, line := range strings.Split(state, "\n") {
		if raw, ok := strings.CutPrefix(line, "entry_conversations="); ok {
			if err := json.Unmarshal([]byte(raw), &conversations); err != nil {
				return nil, "", err
			}
		} else if raw, ok := strings.CutPrefix(line, "entry="); ok {
			metadata, encoded, ok := strings.Cut(raw, " provenance=")
			if !ok {
				return nil, "", errors.New("consolidate: malformed synthetic entry")
			}
			id, _, _ := strings.Cut(metadata, " ")
			decoder := json.NewDecoder(strings.NewReader(encoded))
			var provenance string
			if err := decoder.Decode(&provenance); err != nil {
				return nil, "", err
			}
			text, ok := strings.CutPrefix(encoded[decoder.InputOffset():], " text=")
			if !ok {
				return nil, "", errors.New("consolidate: missing synthetic text")
			}
			var decoded string
			if err := json.Unmarshal([]byte(text), &decoded); err != nil {
				return nil, "", err
			}
			texts[id] = decoded
		}
	}
	for i, a := range ids {
		for _, b := range ids[i+1:] {
			if conversations[a] != "" && conversations[b] != "" && conversations[a] != conversations[b] {
				return []SummaryDraft{{Text: "合成归纳：" + texts[a] + "；" + texts[b], EvidenceEntryIDs: []string{a, b}}}, "synthetic-consolidate", nil
			}
		}
	}
	return []SummaryDraft{}, "synthetic-consolidate", nil
}

type OpenAICompat struct{ Config generate.ChatConfig }

func (c *OpenAICompat) Summarize(ctx context.Context, state string, ids []string) ([]SummaryDraft, string, error) {
	text, err := generate.ChatCompletion(ctx, c.Config, `你是跨会话归纳器。仅总结提供的封闭条目，不得新增事实，不合并人物身份；计划、意向、请求保持原状。结果仅为 proposed。只输出严格 JSON {"summaries":[{"text":"...","evidence_entry_ids":["..."]}]}。最多8条，每条非空且不超过2000字，每条引用至少两个不同会话的已给条目。不确定时返回空summaries；不得宣称覆盖未提供历史。`, state)
	if err != nil {
		return nil, "", err
	}
	var result struct {
		Summaries []SummaryDraft `json:"summaries"`
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.DisallowUnknownFields()
	if err = d.Decode(&result); err != nil {
		return nil, "", fmt.Errorf("consolidate: decode summaries: %w", err)
	}
	if err = d.Decode(&struct{}{}); err != io.EOF {
		return nil, "", errors.New("consolidate: trailing summary response")
	}
	if len(result.Summaries) > 8 {
		return nil, "", errors.New("consolidate: too many summaries")
	}
	return result.Summaries, c.Config.Model, nil
}

type Summary struct {
	Text             string   `json:"text"`
	EvidenceEntryIDs []string `json:"evidence_entry_ids"`
	AssertionState   string   `json:"assertion_state"`
}
type Result struct {
	Summaries      []Summary             `json:"summaries"`
	Coverage       contextbrief.Coverage `json:"coverage"`
	Gaps           []contextbrief.Gap    `json:"gaps"`
	Truncated      bool                  `json:"truncated"`
	SnapshotID     string                `json:"snapshot_id"`
	Model          string                `json:"model"`
	DroppedInvalid int                   `json:"dropped_invalid,omitempty"`
}

func evidenceIndex(snap contextbrief.Snapshot) map[string]string {
	index := make(map[string]string, len(snap.Result.Evidence))
	for _, ev := range snap.Result.Evidence {
		index[ev.ID] = ev.ConversationID
	}
	return index
}
func entryConversations(entry contextbrief.Entry, index map[string]string) map[string]bool {
	conversations := map[string]bool{}
	for _, id := range entry.EvidenceIDs {
		if conversation := index[id]; conversation != "" {
			conversations[conversation] = true
		}
	}
	return conversations
}
func evidenceConversation(snap contextbrief.Snapshot, entryID string) string {
	index := evidenceIndex(snap)
	for _, entry := range contextbrief.Entries(snap.Result) {
		if entry.ID == entryID {
			for _, id := range entry.EvidenceIDs {
				if index[id] != "" {
					return index[id]
				}
			}
		}
	}
	return ""
}
func distinctConversations(snap contextbrief.Snapshot) int {
	index := evidenceIndex(snap)
	conversations := map[string]bool{}
	for _, entry := range contextbrief.Entries(snap.Result) {
		for _, id := range entry.EvidenceIDs {
			if conversation := index[id]; conversation != "" {
				conversations[conversation] = true
			}
		}
	}
	return len(conversations)
}
func renderState(snap contextbrief.Snapshot) (string, []string) {
	var state strings.Builder
	ids := make([]string, 0)
	conversations := make(map[string]string)
	index := evidenceIndex(snap)
	for _, e := range contextbrief.Entries(snap.Result) {
		conversation := ""
		for _, id := range e.EvidenceIDs {
			if index[id] != "" {
				conversation = index[id]
				break
			}
		}
		text, _ := json.Marshal(e.Text)
		provenance, _ := json.Marshal(e.Provenance)
		fmt.Fprintf(&state, "entry=%s assertion=%s provenance=%s text=%s\n", e.ID, e.AssertionState, provenance, text)
		ids = append(ids, e.ID)
		conversations[e.ID] = conversation
	}
	closed, _ := json.Marshal(ids)
	sources, _ := json.Marshal(conversations)
	fmt.Fprintf(&state, "entry_ids=%s\nentry_conversations=%s\n", closed, sources)
	return state.String(), ids
}
func validateDrafts(snap contextbrief.Snapshot, drafts []SummaryDraft) ([]Summary, int) {
	index := evidenceIndex(snap)
	allowed := make(map[string]map[string]bool)
	for _, entry := range contextbrief.Entries(snap.Result) {
		allowed[entry.ID] = entryConversations(entry, index)
	}
	out := []Summary{}
	dropped := 0
	for i, d := range drafts {
		valid := i < 8 && strings.TrimSpace(d.Text) != "" && utf8.ValidString(d.Text) && utf8.RuneCountInString(d.Text) <= 2000 && len(d.EvidenceEntryIDs) > 0
		convs := map[string]bool{}
		for _, id := range d.EvidenceEntryIDs {
			conversations, ok := allowed[id]
			if !ok {
				valid = false
			}
			for c := range conversations {
				convs[c] = true
			}
		}
		if !valid || len(convs) < 2 {
			dropped++
			continue
		}
		out = append(out, Summary{Text: d.Text, EvidenceEntryIDs: d.EvidenceEntryIDs, AssertionState: "proposed"})
	}
	return out, dropped
}
