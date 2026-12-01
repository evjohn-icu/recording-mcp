package memory

import (
	"testing"

	"recordingmcp/internal/asrinput"
)

func TestQueryNotesByCurrentDiarizationSpeaker(t *testing.T) {
	s := openTempStore(t)
	ctx := t.Context()
	result, err := s.IngestTranscript(ctx, whisperSegment("segment", "rev-1", 0, []asrinput.Turn{
		diarTurn("intro", 1, "The meeting starts", 0, 1000, nil),
		diarTurn("reply", 2, "We approved the proposal", 1000, 2000, nil),
	}))
	if err != nil {
		t.Fatal(err)
	}
	recording := result.RecordingID
	turns := currentTurnIDs(t, s, recording)
	if len(turns) != 2 {
		t.Fatalf("got %d turns, want 2", len(turns))
	}
	const summary = "The proposal was approved"
	if err := s.ApplyAnnotations(ctx, result.ConversationID, "", Annotations{
		ConversationID: result.ConversationID, AnnotationVersion: "ann-1", Title: "Meeting",
		Notes: []NoteAnnotation{{ID: "approval", Kind: "observation", Summary: summary, EvidenceTurnIDs: turns}},
	}); err != nil {
		t.Fatal(err)
	}
	// Only the secondary evidence carries the projected label.
	seedDiarizationRun(t, s, recording, "run-1", "gen-1", 0, 2000, "succeeded", true, nil)
	seedTurnMapRows(t, s, recording, "run-1", turns[1:], "SPEAKER_00")
	q := Query{RecordingID: recording, SpeakerScopedID: diarLabel("run-1", "SPEAKER_00")}
	page, err := s.Query(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Summary != summary {
		t.Fatalf("current speaker query items = %+v, want the approval note", page.Items)
	}

	// Leave the old projection row in place while a new run is pending.
	seedDiarizationRun(t, s, recording, "run-2", "gen-2", 0, 2000, "queued", false, nil)
	q.IncludeStale = true
	q.IncludeAmbient = true
	page, err = s.Query(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 0 {
		t.Fatalf("invalidated speaker query items = %+v, want none", page.Items)
	}
}
