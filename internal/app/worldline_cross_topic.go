package app

import (
	"context"
	"log"
	"sort"
	"strings"

	"recordingmcp/internal/decision"
	"recordingmcp/internal/semantic"
	"recordingmcp/internal/topiccandidate"
)

const worldlineCrossTopicRubricVersion = "worldline-semantic-cross-topic-v1"

type crossTopicEntry struct {
	title, threadID string
	entry           WorldlineThreadEntry
}

func worldlinePairRubric(pair semanticPair) string {
	if pair.CrossThread {
		return worldlineCrossTopicRubricVersion
	}
	return worldlineSemanticRubricVersion
}
func worldlineQuestionForPair(pair semanticPair) decision.Question {
	q := worldlineSemanticQuestion(pair.ID)
	if pair.CrossThread {
		q.Instructions = strings.Replace(q.Instructions, "Both items have the same normalized source-topic title.", "The items have different source-topic titles. Different titles alone are not evidence of unrelated content.", 1)
		q.Criteria["unrelated"] = "The supplied excerpts concern unrelated content; different topic titles alone do not establish this relation."
	}
	return q
}

func (s *WorldlineService) collectSemanticPairs(ctx context.Context, topics []WorldlineTopic, limit int) ([]semanticPair, int) {
	pairs, total, _, _ := s.collectSemanticPairCandidates(ctx, topics, limit)
	return pairs, total
}

func (s *WorldlineService) collectSemanticPairCandidates(ctx context.Context, topics []WorldlineTopic, limit int) ([]semanticPair, int, string, int) {
	// The baseline is frozen before querying the optional supplemental backend.
	baseline, totalBaseline := collectWorldlineSemanticPairs(topics, int(^uint(0)>>1))
	if limit <= 0 {
		return []semanticPair{}, totalBaseline, "not_configured", 0
	}
	built := buildWorldlineThreadDetails(topics)
	anchors := []crossTopicEntry{}
	entries := map[string][]WorldlineThreadEntry{}
	titles := map[string]string{}
	noteThreads := map[string]map[string]bool{}
	turnThreads := map[string]map[string]bool{}
	index := func(m map[string]map[string]bool, id, thread string) {
		if id == "" {
			return
		}
		if m[id] == nil {
			m[id] = map[string]bool{}
		}
		m[id][thread] = true
	}
	for _, thread := range built {
		titles[thread.thread.ID] = thread.thread.Title
		for _, entry := range thread.entries {
			if entry.Category != "facts" || entry.MentionedAt == nil {
				continue
			}
			anchors = append(anchors, crossTopicEntry{thread.thread.Title, thread.thread.ID, entry})
			entries[thread.thread.ID] = append(entries[thread.thread.ID], entry)
			id, _ := entry.Claim.Metadata["source_note_id"].(string)
			index(noteThreads, id, thread.thread.ID)
			for _, ev := range entry.Evidence {
				index(turnThreads, ev.TurnID, thread.thread.ID)
			}
		}
	}
	sort.Slice(anchors, func(i, j int) bool {
		a, b := anchors[i].entry, anchors[j].entry
		if !a.MentionedAt.Equal(*b.MentionedAt) {
			return a.MentionedAt.After(*b.MentionedAt)
		}
		return a.ID < b.ID
	})
	anchors = anchors[:min(8, len(anchors))]
	status := "not_configured"
	ready := false
	if s.Semantic != nil {
		var err error
		ready, err = s.Semantic.Ready(ctx)
		if err != nil {
			status = "degraded"
			log.Printf("worldline supplemental semantic_status=degraded: %v", err)
		} else if ready {
			status = "ready"
		} else {
			status = "index_empty"
		}
	}
	semanticHits := make([][]semantic.SemanticHit, len(anchors))
	if ready {
		for i, a := range anchors {
			hits, err := s.Semantic.Search(ctx, a.title, semantic.SearchOptions{Kinds: []string{"note", "turn"}, Limit: 200})
			if err != nil {
				status = "degraded"
				semanticHits = nil
				log.Printf("worldline supplemental semantic_status=degraded: %v", err)
				break
			}
			semanticHits[i] = hits
		}
	}
	extra := []semanticPair{}
	seen := map[string]bool{}
	for _, p := range baseline {
		seen[p.Earlier.EntryID+"\x00"+p.Later.EntryID] = true
	}
	for ai, anchor := range anchors {
		others := []topiccandidate.Topic{}
		for id, title := range titles {
			if id != anchor.threadID && normalizeTopicTitle(title) != normalizeTopicTitle(anchor.title) {
				others = append(others, topiccandidate.Topic{ID: id, Title: title})
			}
		}
		lexical := topiccandidate.Rank([]string{anchor.entry.Summary, anchor.title}, []string{anchor.title}, others)
		scores := map[string]float64{}
		if semanticHits != nil {
			for _, hit := range semanticHits[ai] {
				var mapped map[string]bool
				switch hit.Kind {
				case "note":
					mapped = noteThreads[hit.ArtifactID]
				case "turn":
					mapped = turnThreads[hit.ArtifactID]
				}
				for id := range mapped {
					if id != anchor.threadID && normalizeTopicTitle(titles[id]) != normalizeTopicTitle(anchor.title) {
						if old, ok := scores[id]; !ok || hit.Score > old {
							scores[id] = hit.Score
						}
					}
				}
			}
		}
		sem := []topiccandidate.RankedTopic{}
		for id, score := range scores {
			sem = append(sem, topiccandidate.RankedTopic{Topic: topiccandidate.Topic{ID: id, Title: titles[id]}, SemanticScore: score})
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
		added := 0
		for _, topic := range shortlist {
			if added == 2 {
				break
			}
			if topic.LexicalScore <= 0 && topic.SemanticRank <= 0 {
				continue
			}
			var prior *WorldlineThreadEntry
			for _, entry := range entries[topic.ID] {
				if entry.MentionedAt.After(*anchor.entry.MentionedAt) || !entriesSpanConversations(entry, anchor.entry) {
					continue
				}
				knownA := entry.SubjectKey != "" && !strings.HasPrefix(entry.SubjectKey, "unknown:")
				knownB := anchor.entry.SubjectKey != "" && !strings.HasPrefix(anchor.entry.SubjectKey, "unknown:")
				if knownA && knownB && entry.SubjectKey != anchor.entry.SubjectKey {
					continue
				}
				if prior == nil || entry.MentionedAt.After(*prior.MentionedAt) || (entry.MentionedAt.Equal(*prior.MentionedAt) && entry.ID < prior.ID) {
					copy := entry
					prior = &copy
				}
			}
			if prior == nil {
				continue
			}
			earlier, later := *prior, anchor.entry
			earlierTitle, laterTitle := topic.Title, anchor.title
			if earlier.MentionedAt.Equal(*later.MentionedAt) && earlier.ID > later.ID {
				earlier, later = later, earlier
				earlierTitle, laterTitle = laterTitle, earlierTitle
			}
			key := earlier.ID + "\x00" + later.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			identity := "unconfirmed_identity_text_only"
			if earlier.SubjectKey != "" && later.SubjectKey != "" && !strings.HasPrefix(earlier.SubjectKey, "unknown:") && !strings.HasPrefix(later.SubjectKey, "unknown:") {
				identity = "same_confirmed_subject"
			}
			extra = append(extra, semanticPair{ID: "pair-cross-" + shortHash(key), Title: laterTitle, CrossThread: true, EarlierTitle: earlierTitle, LaterTitle: laterTitle, IdentityStatus: identity, Earlier: semanticPairEntry(earlier), Later: semanticPairEntry(later), MentionedAt: later.MentionedAt})
			added++
		}
	}
	supplemental := min(16, len(extra))
	baseSlots := min(len(baseline), max(0, limit-16))
	extraSlots := min(supplemental, limit-baseSlots)
	baseSlots = min(len(baseline), limit-extraSlots)
	out := make([]semanticPair, 0, baseSlots+extraSlots)
	out = append(out, baseline[:baseSlots]...)
	out = append(out, extra[:extraSlots]...)
	return out, totalBaseline + len(extra), status, len(extra)
}
