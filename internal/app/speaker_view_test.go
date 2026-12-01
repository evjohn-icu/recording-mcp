package app

import (
	"context"
	"encoding/json"
	"testing"
)

func TestSpeakerConfirmedTracksBindingRevocation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	turnID := f.turnRowID(t, "seg-a", "t-1")
	label := "spk:device-1:1"
	if _, err := f.store.DB().Exec(`UPDATE turns SET speaker_scoped_id=? WHERE id=?`, label, turnID); err != nil {
		t.Fatal(err)
	}
	binding, err := f.store.ProposeSpeakerBinding(ctx, f.recordingID, label, "rev-1", []string{turnID}, "test-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ConfirmSpeakerBinding(ctx, binding.ID, "person:alice", "reviewer"); err != nil {
		t.Fatal(err)
	}

	assertConfirmed := func(want bool) {
		t.Helper()
		page, err := f.svc.TurnPage(ctx, f.conversationID, f.recordingID, false, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, turn := range page.Items {
			if turn.ID == turnID {
				found = true
				if turn.SpeakerConfirmed != want {
					t.Errorf("TurnView SpeakerConfirmed = %v, want %v", turn.SpeakerConfirmed, want)
				}
			}
		}
		if !found {
			t.Fatalf("turn %s missing from TurnPage", turnID)
		}
		item, err := f.svc.GetWebItem(ctx, turnID)
		if err != nil {
			t.Fatal(err)
		}
		if item.Item.SpeakerConfirmed != want {
			t.Errorf("ItemView SpeakerConfirmed = %v, want %v", item.Item.SpeakerConfirmed, want)
		}
	}

	assertConfirmed(true)
	if _, err := f.store.RevokeSpeakerBinding(ctx, binding.ID, "reviewer", "identity withdrawn"); err != nil {
		t.Fatal(err)
	}
	assertConfirmed(false)
}

// seedAppDiarizationRun inserts the queue job, diarization run, speaker
// segment events and head for the fixture recording. It mirrors the
// audioanalysis enqueue/commit state so app-level tests can drive the
// projection without a Python adapter.
func seedAppDiarizationRun(t *testing.T, f *fixture, runID string, events map[string][2]int64) string {
	t.Helper()
	recording := f.recordingID
	if _, err := f.store.DB().Exec(`INSERT INTO processing_jobs(id,stage,input_snapshot_id,idempotency_key,status,priority,payload_json,max_attempts,attempt_count,available_at,created_at,updated_at)
		 VALUES(?, 'audio_diarization', ?, ?, 'succeeded', 0, '{}', 3, 0, 1, 1, 1)`,
		"job:"+runID, recording, "audio|"+recording+"|diarization|"+runID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO audio_analysis_runs(id,job_id,recording_id,source_audio_sha256,input_sha256,transcript_revision,source_attachment_ids_json,
		 source_snapshot_sha256,capability,start_ms,end_ms,model_id,model_revision,config_sha256,generation,status,active,result_json,created_at,updated_at)
		 VALUES(?,?,?,'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
		 NULL,'[]','','diarization',0,3000,'pyannote','community-1','bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',?, 'succeeded',1,'{}',1,1)`,
		runID, "job:"+runID, recording, runID); err != nil {
		t.Fatal(err)
	}
	for speaker, bounds := range events {
		payload, err := json.Marshal(map[string]any{"speaker": speaker, "source_kind": "unknown"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.DB().Exec(`INSERT INTO audio_analysis_events(id,run_id,event_type,start_ms,end_ms,confidence,payload_json)
			 VALUES(?,?,'speaker_segment',?,?,NULL,?)`,
			"ev:"+runID+":"+speaker, runID, bounds[0], bounds[1], string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.DB().Exec(`INSERT INTO audio_analysis_heads(recording_id,capability,desired_job_id,current_run_id) VALUES(?,'diarization',?,?)
		 ON CONFLICT(recording_id,capability) DO UPDATE SET desired_job_id=excluded.desired_job_id,current_run_id=excluded.current_run_id`,
		recording, "job:"+runID, runID); err != nil {
		t.Fatal(err)
	}
	return "diar:" + runID + ":SPEAKER_00"
}

// TestDiarizationSpeakersFlowThroughSpeakerReview proves the end-to-end review
// path over Community-1 diarization labels: whisper-style turns without ASR
// speaker labels read run-scoped anonymous labels after the projection
// refresh, the review APIs accept those labels with evidence from the active
// revision, and a confirmed identity resolves on every app read until it is
// revoked. A transcript correction re-runs the projection without inheriting
// the identity.
func TestDiarizationSpeakersFlowThroughSpeakerReview(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	label := seedAppDiarizationRun(t, f, "run-1", map[string][2]int64{
		"SPEAKER_00": {1000, 2000},
		"SPEAKER_01": {2000, 3000},
	})

	// The correction re-ingest refreshes the projection onto the new revision
	// (the commit path is covered by the audioanalysis tests).
	if _, err := f.svc.CorrectTranscriptSegment(ctx, f.conversationID, f.recordingID, "seg-a", "rev-1", "rev-2",
		map[string]string{"t-1": "第一条原始转写", "t-2": "第二条原始转写"}); err != nil {
		t.Fatal(err)
	}
	rev2RowID := func(name string) string {
		t.Helper()
		var id string
		if err := f.store.DB().QueryRow(`SELECT id FROM turns WHERE recording_id=? AND original_turn_id=?`,
			f.recordingID, "seg-a/rev-2/"+name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	t1, t2 := rev2RowID("t-1"), rev2RowID("t-2")

	page, err := f.svc.TurnPage(ctx, f.conversationID, f.recordingID, false, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	turnView := func(page TurnPage, id string) (TurnView, bool) {
		for _, turn := range page.Items {
			if turn.ID == id {
				return turn, true
			}
		}
		return TurnView{}, false
	}
	view, found := turnView(page, t1)
	if !found {
		t.Fatalf("turn %s missing from TurnPage", t1)
	}
	if view.SpeakerScopedID == nil || *view.SpeakerScopedID != label {
		t.Fatalf("TurnPage t-1 label = %v, want %s", view.SpeakerScopedID, label)
	}
	if view.SpeakerConfirmed {
		t.Fatal("unreviewed diarization speaker must not be confirmed")
	}
	if _, found := turnView(page, t2); !found {
		t.Fatalf("turn %s missing from TurnPage", t2)
	}

	// The review APIs accept the run-scoped label with evidence from the
	// active revision.
	proposal, err := f.svc.ProposeSpeakerBinding(ctx, f.recordingID, label, "rev-2", []string{t1}, "review-model")
	if err != nil {
		t.Fatalf("propose diarization binding: %v", err)
	}
	confirmed, err := f.svc.ConfirmSpeakerBinding(ctx, proposal.ID, "person:alice", "local-web")
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.PersonID != "person:alice" || confirmed.Status != "confirmed" {
		t.Fatalf("confirmed binding = %+v", confirmed)
	}

	page, err = f.svc.TurnPage(ctx, f.conversationID, f.recordingID, false, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	view, _ = turnView(page, t1)
	if view.SpeakerPersonID == nil || *view.SpeakerPersonID != "person:alice" || !view.SpeakerConfirmed {
		t.Fatalf("TurnPage after confirm = %+v", view)
	}
	item, err := f.svc.GetWebItem(ctx, t1)
	if err != nil {
		t.Fatal(err)
	}
	if item.Item.SpeakerPersonID == nil || *item.Item.SpeakerPersonID != "person:alice" || !item.Item.SpeakerConfirmed {
		t.Fatalf("GetWebItem after confirm = %+v", item.Item)
	}
	ev, err := f.svc.WebEvidenceContext(ctx, t1, 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range ev.Turns {
		if turn.ID == t1 && (turn.SpeakerScopedID == nil || *turn.SpeakerScopedID != label) {
			t.Fatalf("evidence turn label = %v, want %s", turn.SpeakerScopedID, label)
		}
		if turn.ID == t1 && (turn.SpeakerPersonID == nil || *turn.SpeakerPersonID != "person:alice") {
			t.Fatalf("evidence turn person = %v, want person:alice", turn.SpeakerPersonID)
		}
	}

	if _, err := f.svc.RevokeSpeakerBinding(ctx, confirmed.ID, "local-web", "wrong voice"); err != nil {
		t.Fatal(err)
	}
	page, err = f.svc.TurnPage(ctx, f.conversationID, f.recordingID, false, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	view, _ = turnView(page, t1)
	if view.SpeakerPersonID != nil || view.SpeakerConfirmed {
		t.Fatalf("TurnPage after revoke = %+v", view)
	}
}
