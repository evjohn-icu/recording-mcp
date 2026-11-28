package contextbuild

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/memory"
	"recordingmcp/internal/semantic"
)

func TestFusionDefaultsToRawByteIdentical(t *testing.T) {
	f := newFixture(t)
	f.conversation("conv:fusion", "Fusion", "rec:fusion")
	f.recording("rec:fusion", "conv:fusion", nil)
	f.turn("turn:fusion", "conv:fusion", "rec:fusion", 0, 0, nil, "融合实验测试")
	for _, version := range []string{"v1", "v2", "v3"} {
		req := Request{Query: "融合实验", Mode: ModeLexical, RetrievalVersion: version}
		a := f.build(nil, req)
		req.Fusion = "raw"
		b := f.build(nil, req)
		aj, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		bj, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		if string(aj) != string(bj) {
			t.Fatalf("%s differs: %s\n%s", version, aj, bj)
		}
		if strings.Contains(string(aj), "retrieval_ranks") || strings.Contains(string(aj), `"fusion"`) {
			t.Fatalf("raw adds experimental fields: %s", aj)
		}
	}
}

func TestFusionRejectsInvalidCombination(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	tests := []struct {
		name string
		req  Request
		want string
	}{
		{"v1", Request{Query: "query", Fusion: "rrf", RetrievalVersion: "v1"}, "build_context: rrf requires retrieval_version v2"},
		{"v3", Request{Query: "query", Fusion: "rrf", RetrievalVersion: "v3"}, "build_context: rrf requires retrieval_version v2"},
		{"recency", Request{Query: "query", Fusion: "rrf", RetrievalVersion: "v2", Now: &now}, "build_context: rrf requires a non-empty query and no recency bonus"},
		{"empty", Request{Query: "  ", Fusion: "rrf", RetrievalVersion: "v2"}, "build_context: rrf requires a non-empty query and no recency bonus"},
		{"invalid", Request{Query: "query", Fusion: "weighted"}, "build_context: fusion must be raw or rrf"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Build(context.Background(), Deps{Store: f.store, DB: f.db}, test.req)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v; want %s", err, test.want)
			}
		})
	}
}

func TestRRFIgnoresTopicScopedQueries(t *testing.T) {
	f := newFixture(t)
	for _, ids := range [][]string{{"topic:one"}, {""}} {
		_, err := Build(context.Background(), Deps{Store: f.store, DB: f.db}, Request{Query: "query", RetrievalVersion: "v2", Fusion: "rrf", TopicIDs: ids})
		if err == nil || err.Error() != "build_context: rrf does not support topic-scoped queries" {
			t.Fatalf("ids=%v error=%v", ids, err)
		}
	}
}

func TestRRFUsesDirectBranchRanksOnly(t *testing.T) {
	c := newCandidateSet()
	both := memory.Item{ID: "both", Kind: "turn", Content: "query"}
	nav := memory.Item{ID: "nav", Kind: "turn"}
	link := memory.Item{ID: "link", Kind: "turn"}
	c.add(both, SourceLexical, 7, 2, nil, nil)
	c.add(both, SourceLexical, 9, 5, nil, nil)
	c.add(both, SourceSemantic, .5, 1, nil, nil)
	c.add(both, SourceNav, 1, 0, nil, nil)
	c.add(both, SourceLink, 1, 0, nil, []string{"link:one"})
	c.add(nav, SourceNav, 1, 0, nil, nil)
	c.add(link, SourceLink, .7, 0, nil, []string{"link:one"})
	before := rankingFor([]memory.Item{both, nav, link}, c, false)
	c.applyRRF()
	ranks := rankingFor([]memory.Item{both, nav, link}, c, true)
	want := 1.0/62 + .8/61
	if math.Abs(ranks[0].Score-want) > 1e-9 {
		t.Fatalf("score=%g want=%g", ranks[0].Score, want)
	}
	if !reflect.DeepEqual(ranks[0].Ranks, map[string]int{SourceLexical: 2, SourceSemantic: 1}) || ranks[0].Branches[SourceLexical] != 9 {
		t.Fatalf("ranking=%+v", ranks[0])
	}
	for i := 1; i < len(ranks); i++ {
		if ranks[i].Score != before[i].Score || len(ranks[i].Ranks) != 0 {
			t.Fatalf("expansion changed: before=%+v after=%+v", before[i], ranks[i])
		}
	}
}

func TestRRFPreservesQueryMatchTierAndNavigationOrder(t *testing.T) {
	c := newCandidateSet()
	full := memory.Item{ID: "full", Kind: "turn", Content: "full query match"}
	direct := memory.Item{ID: "semantic", Kind: "turn", Content: "related text"}
	nav := memory.Item{ID: "nav", Kind: "turn"}
	link := memory.Item{ID: "link", Kind: "turn"}
	c.add(full, SourceLexical, .01, 20, nil, nil)
	c.add(direct, SourceSemantic, 1, 1, nil, nil)
	c.add(nav, SourceNav, 1, 0, nil, nil)
	c.add(link, SourceLink, 1, 0, nil, nil)
	c.applyRRF()
	got := candidateItems(c.sorted("query"))
	if !reflect.DeepEqual(itemIDs(got), []string{"full", "semantic", "link", "nav"}) {
		t.Fatalf("order=%v", itemIDs(got))
	}
}

func TestRRFSemanticRanksKeepFilteredPositions(t *testing.T) {
	f := newFixture(t)
	f.conversation("conv:rank", "Rank", "rec:rank")
	f.recording("rec:rank", "conv:rank", nil)
	f.turn("turn:ambient", "conv:rank", "rec:rank", 0, 0, nil, "ambient")
	f.exec(`INSERT INTO turn_classes(turn_id,class,subtype,method,created_at) VALUES('turn:ambient','ambient','media','rule',0)`)
	f.turn("turn:current", "conv:rank", "rec:rank", 1, 1000, nil, "relevant text")
	pkg := f.buildSemantic(&fakeSemantic{hits: []semantic.SemanticHit{
		{ArtifactID: "missing", Kind: "turn", Score: 1},
		{ArtifactID: "turn:ambient", Kind: "turn", Score: .9},
		{ArtifactID: "turn:current", Kind: "turn", Score: .8},
		{ArtifactID: "turn:current", Kind: "turn", Score: .95},
	}}, Request{Query: "unmatched", RetrievalVersion: "v2", Fusion: "rrf"})
	rank, ok := rankingOf(pkg, "turn:current")
	if !ok || rank.Ranks[SourceSemantic] != 3 || math.Abs(rank.Score-.8/63) > 1e-9 || rank.Branches[SourceSemantic] != .95 {
		t.Fatalf("ranking=%+v", rank)
	}
	if pkg.Trace.Fusion != "rrf" {
		t.Fatalf("trace=%+v", pkg.Trace)
	}
}
