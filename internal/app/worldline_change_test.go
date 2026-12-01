package app

import (
	"recordingmcp/internal/plane"
	"testing"
	"time"
)

func TestWorldlineChangeReplayAndVersion(t *testing.T) {
	f := newFixture(t)
	events, err := plane.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	svc := &WorldlineService{Time: &TimeService{Store: f.store, Events: events}}
	ctx := t.Context()
	const scope = "profile-test"
	at := time.Now().UTC()
	if _, err := svc.Time.ObserveFact(ctx, scope, FactRequest{Event: plane.Event{ID: "fact-change", Type: "fact.observed", Timestamp: at, ObservedAt: at, Source: "local-web", Content: "synthetic reported circumstance", Confidence: 0.7, StructuredData: map[string]any{"dimension": "topic"}}, Evidence: []EvidenceReference{{TurnID: f.turnRowID(t, "seg-a", "t-1"), Revision: "rev-1"}}}); err != nil {
		t.Fatal(err)
	}
	listed, err := svc.List(ctx, scope, WorldlineQuery{Status: "all", Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	var claim WorldlineClaim
	for _, topic := range listed.Topics {
		for _, lane := range topic.Lanes {
			for _, candidate := range lane.Claims {
				if candidate.CategoryKey == "facts" {
					claim = candidate
				}
			}
		}
	}
	if len(claim.Evidence) == 0 {
		t.Fatal("no source claim")
	}
	ref := claim.Evidence[0]
	req := WorldlineFeedback{ExpectedVersion: listed.Version, Action: "change", TargetClaimID: claim.ID, Summary: "synthetic changed circumstance", Evidence: []EvidenceReference{{TurnID: ref.TurnID, Revision: ref.Revision}}}
	version, err := svc.Feedback(ctx, scope, req)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := svc.List(ctx, scope, WorldlineQuery{Status: "all", Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	if version != updated.Version || version == listed.Version {
		t.Fatalf("response version=%s current=%s previous=%s", version, updated.Version, listed.Version)
	}
	replay, err := svc.Feedback(ctx, scope, req)
	if err != nil || replay != version {
		t.Fatalf("replay version=%s err=%v", replay, err)
	}
	conflict := req
	conflict.Summary = "different request"
	if _, err := svc.Feedback(ctx, scope, conflict); err == nil {
		t.Fatal("changed request reused stale version")
	}
	req.ExpectedVersion = version
	req.Summary = "second changed circumstance"
	if _, err := svc.Feedback(ctx, scope, req); err != nil {
		t.Fatalf("response version cannot be used for next write: %v", err)
	}
}
