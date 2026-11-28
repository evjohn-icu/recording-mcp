// Package topiccandidate ranks topic titles for bounded, evidence-backed candidate discovery.
package topiccandidate

import (
	"sort"
	"strings"
	"unicode"
)

type Topic struct {
	ID    string
	Title string
}
type RankedTopic struct {
	Topic
	LexicalScore  float64
	LexicalRank   int
	SemanticScore float64
	SemanticRank  int
}

func grams(s string) map[string]struct{} {
	runes := []rune(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s))
	out := make(map[string]struct{}, len(runes))
	if len(runes) == 1 {
		out[string(runes)] = struct{}{}
	}
	for i := 1; i < len(runes); i++ {
		out[string(runes[i-1:i+1])] = struct{}{}
	}
	return out
}

func Rank(targetTexts, targetTitles []string, others []Topic) []RankedTopic {
	df := map[string]int{}
	for _, title := range targetTitles {
		for g := range grams(title) {
			df[g]++
		}
	}
	otherGrams := make([]map[string]struct{}, len(others))
	for i, topic := range others {
		otherGrams[i] = grams(topic.Title)
		for g := range otherGrams[i] {
			df[g]++
		}
	}
	targetGrams := make([]map[string]struct{}, len(targetTexts))
	blob := map[string]struct{}{}
	for i, text := range targetTexts {
		targetGrams[i] = grams(text)
		for g := range targetGrams[i] {
			blob[g] = struct{}{}
		}
	}
	rareCut := max(2, (len(targetTitles)+len(others))/100)
	out := make([]RankedTopic, 0, len(others))
	for i, topic := range others {
		ob := otherGrams[i]
		best := 0.
		for _, tb := range targetGrams {
			if len(tb) == 0 {
				continue
			}
			shared := 0
			for g := range tb {
				if _, ok := ob[g]; ok {
					shared++
				}
			}
			best = max(best, float64(shared)/float64(len(tb)))
		}
		rare := 0
		for g := range ob {
			if _, ok := blob[g]; ok && df[g] <= rareCut {
				rare++
			}
		}
		out = append(out, RankedTopic{Topic: topic, LexicalScore: best + .25*float64(rare)/float64(max(len(ob), 1))})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LexicalScore != out[j].LexicalScore {
			return out[i].LexicalScore > out[j].LexicalScore
		}
		if out[i].Title != out[j].Title {
			return out[i].Title < out[j].Title
		}
		return out[i].ID < out[j].ID
	})
	for i := range out {
		out[i].LexicalRank = i + 1
	}
	return out
}

func Merge(lexical, semantic []RankedTopic, limit, lexicalKeep int) []RankedTopic {
	if limit <= 0 {
		return []RankedTopic{}
	}
	if len(semantic) == 0 {
		return append([]RankedTopic{}, lexical[:min(limit, len(lexical))]...)
	}
	byID := make(map[string]RankedTopic, len(lexical)+len(semantic))
	add := func(v RankedTopic) {
		old, ok := byID[v.ID]
		if !ok {
			byID[v.ID] = v
			return
		}
		if old.Title == "" {
			old.Title = v.Title
		}
		old.LexicalScore = max(old.LexicalScore, v.LexicalScore)
		old.SemanticScore = max(old.SemanticScore, v.SemanticScore)
		if v.LexicalRank > 0 && (old.LexicalRank <= 0 || v.LexicalRank < old.LexicalRank) {
			old.LexicalRank = v.LexicalRank
		}
		if v.SemanticRank > 0 && (old.SemanticRank <= 0 || v.SemanticRank < old.SemanticRank) {
			old.SemanticRank = v.SemanticRank
		}
		byID[v.ID] = old
	}
	for _, v := range lexical {
		add(v)
	}
	for _, v := range semantic {
		add(v)
	}
	out := make([]RankedTopic, 0, min(limit, len(byID)))
	seen := map[string]bool{}
	for _, v := range lexical[:min(max(lexicalKeep, 0), len(lexical))] {
		if len(out) == limit {
			break
		}
		if !seen[v.ID] {
			out = append(out, byID[v.ID])
			seen[v.ID] = true
		}
	}
	rest := make([]RankedTopic, 0, len(byID)-len(out))
	for id, v := range byID {
		if !seen[id] {
			rest = append(rest, v)
		}
	}
	score := func(v RankedTopic) float64 {
		s := 0.
		if v.LexicalRank > 0 {
			s += 1 / float64(60+v.LexicalRank)
		}
		if v.SemanticRank > 0 {
			s += 1 / float64(60+v.SemanticRank)
		}
		return s
	}
	sort.Slice(rest, func(i, j int) bool {
		a, b := rest[i], rest[j]
		sa, sb := score(a), score(b)
		if sa != sb {
			return sa > sb
		}
		ar, br := a.LexicalRank, b.LexicalRank
		if ar <= 0 {
			ar = int(^uint(0) >> 1)
		}
		if br <= 0 {
			br = int(^uint(0) >> 1)
		}
		if ar != br {
			return ar < br
		}
		return a.ID < b.ID
	})
	out = append(out, rest[:min(limit-len(out), len(rest))]...)
	return out
}
