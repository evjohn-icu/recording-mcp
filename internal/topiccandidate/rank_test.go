package topiccandidate

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unicode"
)

// legacyScore computes the published Python formula independently of Rank.
func legacyScore(texts, titles []string, others []Topic, title string) float64 {
	grams := func(s string) map[string]bool {
		r := []rune(strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, s))
		m := map[string]bool{}
		if len(r) == 1 {
			m[string(r)] = true
		}
		for i := 1; i < len(r); i++ {
			m[string(r[i-1:i+1])] = true
		}
		return m
	}
	df := map[string]int{}
	for _, s := range titles {
		for g := range grams(s) {
			df[g]++
		}
	}
	for _, o := range others {
		for g := range grams(o.Title) {
			df[g]++
		}
	}
	cutoff := max(2, (len(titles)+len(others))/100)
	ob := grams(title)
	best := 0.
	blob := map[string]bool{}
	for _, text := range texts {
		tb := grams(text)
		n := 0
		for g := range tb {
			blob[g] = true
			if ob[g] {
				n++
			}
		}
		if len(tb) > 0 {
			best = math.Max(best, float64(n)/float64(len(tb)))
		}
	}
	rare := 0
	for g := range ob {
		if blob[g] && df[g] <= cutoff {
			rare++
		}
	}
	return best + .25*float64(rare)/float64(max(len(ob), 1))
}

func TestRankMatchesLegacyCuratorScoring(t *testing.T) {
	for _, set := range []struct {
		texts, titles []string
		others        []Topic
	}{
		{[]string{"门禁与飞书合作咨询", "门禁项目布线"}, []string{"门禁与飞书合作咨询"}, []Topic{{"a", "门禁布线方案"}, {"b", "报餐群使用"}, {"c", "门禁布线方案"}}},
		{[]string{"工牌电池续航反馈", "电池结构改进"}, []string{"工牌电池续航反馈"}, []Topic{{"a", "电池结构"}, {"b", "工牌电池"}, {"c", "工牌  电池"}}},
		{[]string{"A B", "单", ""}, []string{"AB"}, []Topic{{"a", "AB"}, {"b", "ab"}, {"c", "单"}, {"d", ""}}},
	} {
		got := Rank(set.texts, set.titles, set.others)
		want := append([]Topic(nil), set.others...)
		sort.Slice(want, func(i, j int) bool {
			a, b := legacyScore(set.texts, set.titles, set.others, want[i].Title), legacyScore(set.texts, set.titles, set.others, want[j].Title)
			if a != b {
				return a > b
			}
			if want[i].Title != want[j].Title {
				return want[i].Title < want[j].Title
			}
			return want[i].ID < want[j].ID
		})
		for i, v := range got {
			if v.Topic != want[i] || v.LexicalRank != i+1 || math.Abs(v.LexicalScore-legacyScore(set.texts, set.titles, set.others, v.Title)) > 1e-12 {
				t.Fatalf("rank=%+v want=%+v", got, want)
			}
		}
	}
}

func TestMergeKeepsLexicalHead(t *testing.T) {
	lexical := make([]RankedTopic, 60)
	for i := range lexical {
		lexical[i] = RankedTopic{Topic: Topic{ID: fmt.Sprintf("lex-%02d", i)}, LexicalRank: i + 1}
	}
	semantic := make([]RankedTopic, 30)
	for i := range semantic {
		semantic[i] = RankedTopic{Topic: Topic{ID: fmt.Sprintf("sem-%02d", i)}, SemanticRank: i + 1, SemanticScore: 1}
	}
	got := Merge(lexical, semantic, 60, 40)
	if len(got) != 60 {
		t.Fatal(len(got))
	}
	for i := range 40 {
		if got[i].ID != lexical[i].ID {
			t.Fatalf("lexical head changed at %d", i)
		}
	}
	if !reflect.DeepEqual(Merge(lexical, nil, 60, 40), lexical) {
		t.Fatal("nil semantic reordered lexical tail")
	}
	dup := Merge(lexical, []RankedTopic{{Topic: lexical[0].Topic, SemanticRank: 1, SemanticScore: .5}, {Topic: lexical[0].Topic, SemanticRank: 2, SemanticScore: .9}}, 60, 40)
	if dup[0].SemanticScore != .9 || dup[0].SemanticRank != 1 {
		t.Fatalf("duplicate metadata=%+v", dup[0])
	}
}
