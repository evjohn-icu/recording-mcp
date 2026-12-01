package pipeline

import (
	"context"
	"errors"
	"testing"

	"recordingmcp/internal/memorylink"
	"recordingmcp/internal/worker"
)

func TestCurateHandlerRejectsAmbientEvidenceForExternalCommand(t *testing.T) {
	db, _ := openTestDBAndStore(t)
	seedCuratorInput(t, db)
	proposal := `{"proposals":[{"kind":"topic_link","from_topic_id":"topic:target","to_topic_id":"topic:other","relation":"same_topic","reason":"review","evidence_turn_ids":["ct","ca"],"confidence":0.7}]}`
	// The public CLI validator continues to accept existing current ambient rows.
	validated, err := memorylink.ValidateTopicLinks(context.Background(), db, []memorylink.LinkProposal{{Kind: "topic_link", FromTopicID: "topic:target", ToTopicID: "topic:other", Relation: "same_topic", Reason: "review", EvidenceTurnIDs: []string{"ct", "ca"}, Confidence: .7}})
	if err != nil || validated[0].Status != memorylink.LinkStatusValidated {
		t.Fatalf("CLI changed: %+v %v", validated, err)
	}
	job := claimCurateJob(t, db, "curator:target", "v1", "ambient")
	h := CurateHandler{DB: db, Command: "printf '%s' '" + proposal + "' > \"$CONTEXT_PROPOSALS\""}
	ref, err := h.Execute(context.Background(), job)
	if !errors.Is(err, worker.ErrFinalized) || ref != "curate:v1+skipped:source-changed" {
		t.Fatalf("result=%s error=%v", ref, err)
	}
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM memory_links`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("links=%d err=%v", count, err)
	}
}
