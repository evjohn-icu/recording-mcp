package contextbuild

import (
	"context"
	"math"
	"testing"

	"recordingmcp/internal/memory"
	"recordingmcp/internal/semantic"
)

func TestRRFBuildUsesBackendLexicalRankAndFinalBudget(t *testing.T) {
	f := newFixture(t)
	f.conversation("conv:integration", "Fusion integration", "rec:integration")
	f.recording("rec:integration", "conv:integration", nil)
	f.turn("turn:first", "conv:integration", "rec:integration", 0, 0, nil, "设备固件升级")
	f.turn("turn:second", "conv:integration", "rec:integration", 1, 1000, nil, "设备固件升级的测试报告已经提交，请核对详细测试报告")
	f.turn("turn:nav", "conv:integration", "rec:integration", 2, 2000, nil, "本周另有其它讨论")
	query := "设备固件升级"
	page, err := f.store.SearchMemoryV2(context.Background(), memory.MemorySearch{Text: query, Scope: "both", Limit: 64})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Hits) != 2 {
		t.Fatalf("fixture hits=%+v", page.Hits)
	}
	second := page.Hits[1]
	retriever := &fakeSemantic{hits: []semantic.SemanticHit{{Kind: second.Kind, ArtifactID: second.ID, Score: .9}}}
	req := Request{Query: query, ConversationID: "conv:integration", RetrievalVersion: "v2", Fusion: "rrf", MaxItems: 1, MaxBytes: 1024}
	pkg := f.buildSemantic(retriever, req)
	if len(pkg.Items) != 1 || pkg.Items[0].ID != second.ID {
		t.Fatalf("items=%v want %s", itemIDs(pkg.Items), second.ID)
	}
	rank := pkg.Ranking[0]
	if rank.Ranks[SourceLexical] != 2 || rank.Ranks[SourceSemantic] != 1 || math.Abs(rank.Score-(1.0/62+.8/61)) > 1e-9 {
		t.Fatalf("ranking=%+v", rank)
	}
	if !pkg.Truncated || pkg.Trace.Budget.ItemsUsed != 1 {
		t.Fatalf("budget=%+v truncated=%v", pkg.Trace.Budget, pkg.Truncated)
	}
}
