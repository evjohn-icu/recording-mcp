package app

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/semantic"
)

func crossTopicFixture(baseline, extra int) []WorldlineTopic {
	claims := []WorldlineClaim{}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(id, title string, at time.Time) {
		claims = append(claims, WorldlineClaim{ID: id, Summary: "门禁设备项目 " + title, SourceTopicID: title, SourceTopicTitle: title, MentionedAt: &at, Status: "unconfirmed", Evidence: []WorldlineEvidence{{TurnID: "turn-" + id, Revision: "r1", ConversationID: "conv-" + id}}, Metadata: map[string]any{"source_note_id": "note-" + id, "source_note_version": "v1"}})
	}
	for i := range baseline + 1 {
		add(fmt.Sprintf("baseline-%05d", i), "基线话题", start.Add(time.Duration(i)*time.Minute))
	}
	for i := range 8 {
		add(fmt.Sprintf("anchor-%d", i), fmt.Sprintf("门禁设备锚点%d", i), start.Add(100000*time.Minute+time.Duration(i)*time.Minute))
	}
	for i := range extra {
		add(fmt.Sprintf("extra-%d", i), fmt.Sprintf("门禁设备补充%d", i), start.Add(-time.Duration(i+1)*time.Minute))
	}
	return []WorldlineTopic{{ID: "macro", Lanes: []WorldlineLane{{ID: "facts", Category: "facts", Claims: claims}}}}
}

func TestWorldlineCrossTopicBudgetIsPartitioned(t *testing.T) {
	svc := &WorldlineService{}
	topics := crossTopicFixture(140, 16)
	pairs, total := svc.collectSemanticPairs(context.Background(), topics, 128)
	cross := 0
	for _, p := range pairs {
		if p.CrossThread {
			cross++
		}
	}
	if len(pairs) != 128 || cross != 16 || total < 156 {
		t.Fatalf("pairs=%d cross=%d total=%d", len(pairs), cross, total)
	}
	baseline, _ := collectWorldlineSemanticPairs(topics, 128)
	if !reflect.DeepEqual(pairs[:112], baseline[:112]) {
		t.Fatal("baseline priority changed")
	}
	// With only one eligible supplement topic, each anchor adds one pair and
	// the unused eight reserved slots return to the baseline in its order.
	topics = crossTopicFixture(140, 1)
	// Anchors must not propose each other: give them distinct confirmed subjects;
	// the supplement has unknown identity and remains text-only eligible.
	for i := range 141 {
		topics[0].Lanes[0].Claims[i].SubjectKey = "baseline-subject"
	}
	for i := 141; i < 149; i++ {
		topics[0].Lanes[0].Claims[i].SubjectKey = fmt.Sprintf("person-%d", i)
	}
	pairs, total = svc.collectSemanticPairs(context.Background(), topics, 128)
	cross = 0
	for _, p := range pairs {
		if p.CrossThread {
			cross++
		}
	}
	if cross != 8 || len(pairs) != 128 || total != 148 {
		t.Fatalf("refill pairs=%d cross=%d total=%d", len(pairs), cross, total)
	}
	baseline, _ = collectWorldlineSemanticPairs(topics, 128)
	if !reflect.DeepEqual(pairs[:120], baseline[:120]) {
		t.Fatal("baseline refill changed order")
	}
}

type failingWorldlineRetriever struct{}

func (failingWorldlineRetriever) Ready(context.Context) (bool, error) { return true, nil }
func (failingWorldlineRetriever) Describe() string                    { return "fake/provider" }
func (failingWorldlineRetriever) Search(context.Context, string, semantic.SearchOptions) ([]semantic.SemanticHit, error) {
	return nil, errors.New("protocol/database/provider failure")
}
func TestWorldlineSemanticErrorKeepsBaseline(t *testing.T) {
	topics := crossTopicFixture(20, 3)
	svc := &WorldlineService{Semantic: failingWorldlineRetriever{}}
	pairs, _, status, _ := svc.collectSemanticPairCandidates(context.Background(), topics, 128)
	if status != "degraded" {
		t.Fatal(status)
	}
	baseline, _ := collectWorldlineSemanticPairs(topics, 128)
	if !reflect.DeepEqual(pairs[:len(baseline)], baseline) {
		t.Fatal("supplement failure lost baseline")
	}
}

func TestWorldlineCrossTopicRubricDoesNotReuseBaselineCache(t *testing.T) {
	p := semanticPair{ID: "pair", Title: "title"}
	old := worldlinePairCacheKey(p, "model", "weights")
	p.CrossThread = true
	if worldlinePairCacheKey(p, "model", "weights") == old {
		t.Fatal("cross topic reused baseline cache")
	}
	if worldlinePairRubric(p) != "worldline-semantic-cross-topic-v1" {
		t.Fatal(worldlinePairRubric(p))
	}
	q := worldlineQuestionForPair(p)
	for _, criterion := range q.Criteria {
		if strings.Contains(criterion, "same source topic title") {
			t.Fatal("cross topic criterion assumes identical title")
		}
	}
	if strings.Contains(q.Instructions, "same normalized source-topic title") {
		t.Fatal("cross topic question assumes identical title")
	}
}

func TestWorldlineFreezeTotalBoundary(t *testing.T) {
	svc := &WorldlineService{}
	for _, n := range []int{9990, 9993} {
		topics := crossTopicFixture(n, 1)
		for i := range n + 1 {
			topics[0].Lanes[0].Claims[i].SubjectKey = "baseline-subject"
		}
		for i := n + 1; i < n+9; i++ {
			topics[0].Lanes[0].Claims[i].SubjectKey = fmt.Sprintf("anchor-%d", i)
		}
		pairs, total := svc.collectSemanticPairs(context.Background(), topics, 10000)
		if total != n+8 {
			t.Fatalf("total=%d want=%d", total, n+8)
		}
		if n == 9990 && len(pairs) != 9998 {
			t.Fatalf("unnecessarily truncated 9998 to %d", len(pairs))
		}
		if n == 9993 && (total != 10001 || len(pairs) != 10000) {
			t.Fatalf("overflow boundary pairs=%d total=%d", len(pairs), total)
		}
	}
}
