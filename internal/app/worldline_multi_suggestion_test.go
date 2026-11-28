package app

import (
	"context"
	"fmt"
	"testing"
	"time"

	"recordingmcp/internal/plane"
)

func TestWorldlineSuggestionsArePerPair(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := durableWorldlineFixture(t, nil)
	scope := "multi-pair"
	topics, _, _, err := svc.project(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	built := buildWorldlineThreadDetails(topics)
	var entry WorldlineThreadEntry
	if len(built[0].unknown) > 0 {
		entry = built[0].unknown[0]
	} else {
		entry = built[0].entries[0]
	}
	refs, notes, versions := semanticSourcesForClaim(entry.Claim)
	subjects := map[string]string{}
	for _, e := range entry.Claim.Evidence {
		subjects[e.TurnID+"@"+e.Revision] = e.SubjectID
	}
	for i := range 2 {
		now := time.Now().UTC().Add(time.Duration(i) * time.Second)
		ev := plane.Event{ID: fmt.Sprintf("suggestion-%d", i), Type: "worldline.semantic", Timestamp: now, ObservedAt: now, RecordedAt: &now, Source: "local-web", Content: "pair suggestion", Confidence: .8, StructuredData: map[string]any{"scope": scope, "origin": "worldline", "semantic_status": "review_required", "relation": "unrelated", "model": "model", "weights_version": "weights", "source_snapshot_version": worldlineSourceFingerprint(topics), "entry_id": entry.ID, "candidate_pair_id": fmt.Sprintf("pair-%d", i), "source_note_ids": notes, "source_note_versions": versions, "references": evidenceStrings(refs), "source_subjects": subjects}}
		if _, err = svc.Time.Events.Ingest(ctx, []plane.Event{ev}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := svc.Threads(ctx, scope, WorldlineQuery{Limit: 100, Status: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if list.Threads[0].SemanticReviewCount != 2 {
		t.Fatalf("count=%d", list.Threads[0].SemanticReviewCount)
	}
	version := list.Version
	for i := range 2 {
		version, err = svc.ReviewSemanticRelation(ctx, scope, WorldlineSemanticReview{ExpectedVersion: version, SuggestionID: fmt.Sprintf("suggestion-%d", i), Decision: "accept", RequestID: fmt.Sprintf("review-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
	}
	detail, err := svc.Thread(ctx, scope, built[0].thread.ID, WorldlineQuery{Limit: 100, Status: "all"}, 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range append(detail.Entries, detail.UnknownEntries...) {
		if e.ID == entry.ID {
			found = true
			if len(e.SemanticSuggestions) != 2 {
				t.Fatalf("suggestions=%+v", e.SemanticSuggestions)
			}
			for _, s := range e.SemanticSuggestions {
				if s.ReviewStatus != "accept" || s.RequiresReview {
					t.Fatalf("suggestion=%+v", s)
				}
			}
		}
	}
	if !found {
		t.Fatal("entry missing")
	}
}
