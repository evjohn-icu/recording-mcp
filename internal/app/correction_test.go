package app

import (
	"context"
	"testing"

	"recordingmcp/internal/asrinput"
)

func TestSpeakerReviewRequiresActiveRevisionEvidence(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	turnID := f.turnRowID(t, "seg-a", "t-1")
	label := "spk:device-1:1"
	if _, err := f.store.DB().Exec(`UPDATE turns SET speaker_scoped_id=? WHERE id=?`, label, turnID); err != nil {
		t.Fatal(err)
	}
	proposal, err := f.svc.ProposeSpeakerBinding(ctx, f.recordingID, label, "rev-1", []string{turnID}, "")
	if err != nil {
		t.Fatal(err)
	}
	confirmed, err := f.svc.ConfirmSpeakerBinding(ctx, proposal.ID, "person:alice", "local-web")
	if err != nil || confirmed.Status != "confirmed" {
		t.Fatalf("confirm = %+v, %v", confirmed, err)
	}
	if _, err := f.svc.CorrectTranscriptSegment(ctx, f.conversationID, f.recordingID, "seg-a", "rev-1", "rev-2", map[string]string{"t-1": "改正后的逐字稿", "t-2": "第二条原始转写"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ProposeSpeakerBinding(ctx, f.recordingID, label, "rev-1", []string{turnID}, ""); err == nil {
		t.Fatal("proposal against a superseded revision was accepted")
	} else if appErr, ok := AsError(err); !ok || appErr.Status != 409 {
		t.Fatalf("stale proposal error = %v", err)
	}
	if _, err := f.svc.RevokeSpeakerBinding(ctx, confirmed.ID, "local-web", ""); err == nil {
		t.Fatal("review of superseded binding was accepted")
	} else if appErr, ok := AsError(err); !ok || appErr.Status != 409 {
		t.Fatalf("stale review error = %v", err)
	}
}

// TestSpeakerProposalEvidenceValidationErrors pins the error shapes the HTTP
// layer relies on: proposals without evidence are a validation failure (400)
// and proposals citing a turn from another recording are a revision conflict
// (409). Both stay true once the evidence rules move into the store
// transaction, because the service maps the store's rejections onto these
// transport-neutral errors.
func TestSpeakerProposalEvidenceValidationErrors(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	turnID := f.turnRowID(t, "seg-a", "t-1")
	label := "spk:device-1:1"

	// A second provider recording in the same store: its turn is valid
	// evidence for itself, never for the fixture recording. Both turns carry
	// the same label so only the recording differs.
	other := sampleSegment("seg-c", 0, nil, []asrinput.Turn{turnWithTimes("t-c1", 1, "另一个录音的原话", 0, 1000, 2000)})
	other.Source.RecordingID = "rec-provider-2"
	other.Source.ConversationID = "conv-2"
	rep, err := f.store.IngestTranscript(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	var otherTurn string
	if err := f.store.DB().QueryRow(`SELECT id FROM turns WHERE recording_id=? AND original_turn_id=?`,
		rep.RecordingID, originalTurnID("seg-c", "t-c1")).Scan(&otherTurn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`UPDATE turns SET speaker_scoped_id=? WHERE id IN (?, ?)`, label, turnID, otherTurn); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.ProposeSpeakerBinding(ctx, f.recordingID, label, "rev-1", []string{otherTurn}, ""); err == nil {
		t.Fatal("proposal with cross-recording evidence was accepted")
	} else if appErr, ok := AsError(err); !ok || appErr.Status != 409 || appErr.Code != "transcript_revision_conflict" {
		t.Fatalf("cross-recording proposal error = %v", err)
	}
	if _, err := f.svc.ProposeSpeakerBinding(ctx, f.recordingID, label, "rev-1", nil, ""); err == nil {
		t.Fatal("proposal without evidence was accepted")
	} else if appErr, ok := AsError(err); !ok || appErr.Status != 400 || appErr.Code != "validation_failed" {
		t.Fatalf("missing-evidence proposal error = %v", err)
	}

	// The recording's own labeled turn keeps the legal path working.
	proposal, err := f.svc.ProposeSpeakerBinding(ctx, f.recordingID, label, "rev-1", []string{turnID}, "")
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := f.svc.ListSpeakerBindings(ctx, f.recordingID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].ID != proposal.ID {
		t.Fatalf("bindings = %+v, want only the legal proposal", bindings)
	}
}
