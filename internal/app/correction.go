package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/memory"
)

// TranscriptSegment reads the active source snapshot for GUI correction.
func (s *Service) TranscriptSegment(ctx context.Context, conversationID, recordingID, segmentID string) (asrinput.Result, error) {
	return s.Store.TranscriptSegment(ctx, conversationID, recordingID, segmentID)
}

func (s *Service) TranscriptSourceForTurn(ctx context.Context, turnID string) (memory.TranscriptSource, error) {
	return s.Store.TranscriptSourceForTurn(ctx, turnID)
}

// CorrectTranscriptSegment appends a full-segment transcript revision based
// on expectedRevision. The store rejects stale editors and enqueues the usual
// extraction/index jobs through IngestTranscript.
func (s *Service) CorrectTranscriptSegment(ctx context.Context, conversationID, recordingID, segmentID, expectedRevision, newRevision string, texts map[string]string) (memory.IngestReport, error) {
	report, err := s.Store.CorrectTranscriptSegment(ctx, conversationID, recordingID, segmentID, expectedRevision, newRevision, texts)
	var conflict *memory.TranscriptRevisionConflictError
	if errors.As(err, &conflict) {
		return report, &Error{Code: "transcript_revision_conflict", Status: 409, Message: err.Error(), CurrentVersion: conflict.Current}
	}
	return report, err
}

// ListSpeakerBindings returns the recording's versioned speaker review log.
func (s *Service) ListSpeakerBindings(ctx context.Context, recordingID, speakerScopedID string) ([]memory.SpeakerBinding, error) {
	return s.Store.ListSpeakerBindings(ctx, recordingID, speakerScopedID)
}

// speakerEvidenceError maps the store's evidence conflict onto the
// transport-neutral 409 the HTTP layer has always returned for speaker
// evidence outside the active transcript revision. Other errors pass through
// unchanged.
func speakerEvidenceError(err error, message string) error {
	var conflict *memory.SpeakerEvidenceConflictError
	if errors.As(err, &conflict) {
		return &Error{Code: "transcript_revision_conflict", Status: 409, Message: message}
	}
	return err
}

// ProposeSpeakerBinding validates the proposal's input shape and hands the
// evidence invariants to the store, which enforces them in the same
// transaction that writes the binding: evidence must be non-empty and every
// cited turn must belong to the recording's active transcript revision under
// the proposed label. Speaker identities remain recording- and revision-scoped.
func (s *Service) ProposeSpeakerBinding(ctx context.Context, recordingID, speakerScopedID, transcriptRevision string, evidenceTurnIDs []string, model string) (memory.SpeakerBinding, error) {
	if strings.TrimSpace(recordingID) == "" || strings.TrimSpace(transcriptRevision) == "" || strings.TrimSpace(speakerScopedID) == "" || len(evidenceTurnIDs) == 0 {
		return memory.SpeakerBinding{}, validationError("recording_id, transcript_revision, speaker_scoped_id and evidence_turn_ids are required")
	}
	binding, err := s.Store.ProposeSpeakerBinding(ctx, recordingID, speakerScopedID, transcriptRevision, evidenceTurnIDs, model)
	if err != nil {
		return memory.SpeakerBinding{}, speakerEvidenceError(err, "speaker evidence is not in the requested active transcript revision")
	}
	return binding, nil
}

func (s *Service) ConfirmSpeakerBinding(ctx context.Context, bindingID, personID, reviewer string) (memory.SpeakerBinding, error) {
	if strings.TrimSpace(bindingID) == "" {
		return memory.SpeakerBinding{}, validationError("binding_id is required")
	}
	binding, err := s.Store.ConfirmSpeakerBinding(ctx, bindingID, personID, reviewer)
	if err != nil {
		return memory.SpeakerBinding{}, s.reviewBindingError(err)
	}
	return binding, nil
}

func (s *Service) RejectSpeakerBinding(ctx context.Context, bindingID, reviewer, note string) (memory.SpeakerBinding, error) {
	if strings.TrimSpace(bindingID) == "" {
		return memory.SpeakerBinding{}, validationError("binding_id is required")
	}
	binding, err := s.Store.RejectSpeakerBinding(ctx, bindingID, reviewer, note)
	if err != nil {
		return memory.SpeakerBinding{}, s.reviewBindingError(err)
	}
	return binding, nil
}

func (s *Service) RevokeSpeakerBinding(ctx context.Context, bindingID, reviewer, note string) (memory.SpeakerBinding, error) {
	if strings.TrimSpace(bindingID) == "" {
		return memory.SpeakerBinding{}, validationError("binding_id is required")
	}
	binding, err := s.Store.RevokeSpeakerBinding(ctx, bindingID, reviewer, note)
	if err != nil {
		return memory.SpeakerBinding{}, s.reviewBindingError(err)
	}
	return binding, nil
}

// reviewBindingError maps the store's review rejections onto their
// transport-neutral errors: an unknown binding is 404 and evidence outside the
// binding's active transcript revision is the usual 409 conflict. Everything
// else passes through. The store owns the rules themselves (status machine,
// label currency, evidence currency) inside its transaction, so MCP and HTTP
// share one rule set.
func (s *Service) reviewBindingError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return notFoundError("speaker binding not found")
	}
	return speakerEvidenceError(err, "speaker binding evidence belongs to a superseded transcript revision")
}
