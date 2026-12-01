package audioanalysis

import (
	"context"
	"testing"
	"time"
)

// The diarization commit owns the speaker_turn_map projection: a succeeded
// run writes one row per conservatively attributable turn, a new generation
// clears the projection the moment it is enqueued (so the old labels and their
// identities disappear while the rerun is queued/running), and a failed or
// superseded attempt never leaves a projection behind.

func mapRowsForTurn(t *testing.T, f *audioFixture, turnID string) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT speaker_scoped_id FROM speaker_turn_map WHERE turn_id=? ORDER BY speaker_scoped_id`, turnID)
	if err != nil {
		t.Fatalf("speaker_turn_map: %v", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var label string
		if err := rows.Scan(&label); err != nil {
			t.Fatal(err)
		}
		out = append(out, label)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func mapRowsForRecording(t *testing.T, f *audioFixture) int {
	t.Helper()
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM speaker_turn_map WHERE recording_id=?`, f.recording).Scan(&count); err != nil {
		t.Fatalf("speaker_turn_map: %v", err)
	}
	return count
}

// TestDiarizationCommitProjectsSpeakerTurnMap covers the write side: commit
// projects clean turns only, enqueueing a rerun clears the projection before
// the new run commits, and a failed attempt leaves nothing behind.
func TestDiarizationCommitProjectsSpeakerTurnMap(t *testing.T) {
	f := newAudioFixture(t)
	ctx := context.Background()

	// The fixture turn t:1 carries the ASR label "speaker:host" and covers the
	// whole window; add one unlabeled turn so the projection has work.
	if _, err := f.db.Exec(`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json)
		 VALUES('t:2',?,?,0,0,1000,NULL,NULL,'无标签的转写内容','sha','rev-1','t:2','{}')`, f.conversation, f.recording); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO attachment_turns(attachment_id,turn_id) VALUES('att:1','t:2')`); err != nil {
		t.Fatal(err)
	}

	out := f.enqueue(CapabilityDiarization, "proj-1", nil)
	job := f.claim(out.JobID)
	req := f.request(CapabilityDiarization, "proj-1", nil)
	res := f.result(req, StatusSucceeded, []Event{{
		ID: "seg-0-proj-1", EventType: EventSpeakerSegment, StartMS: 0, EndMS: 1000,
		Payload: map[string]any{"speaker": "SPEAKER_00", "source_kind": "unknown"},
	}})
	if _, err := f.audio.Commit(ctx, CommitInput{JobID: out.JobID, LeaseToken: job.LeaseToken, Result: res, Now: time.Now()}); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	got := mapRowsForTurn(t, f, "t:2")
	if len(got) != 1 || got[0] != "diar:"+out.RunID+":SPEAKER_00" {
		t.Fatalf("t:2 projection = %v, want [diar:%s:SPEAKER_00]", got, out.RunID)
	}
	// The ASR-labelled turn is never mapped: the read layer would otherwise
	// disagree with itself about which label applies.
	if rows := mapRowsForTurn(t, f, "t:1"); len(rows) != 0 {
		t.Fatalf("t:1 projection = %v, want none (turn carries an ASR label)", rows)
	}

	// Rerunning clears the projection immediately: while the new generation is
	// queued, no read may show the old labels or their identities.
	if _, ok := f.current(CapabilityDiarization); !ok {
		t.Fatal("run-1 should be current before the rerun")
	}
	out2 := f.enqueue(CapabilityDiarization, "proj-2", nil)
	if rows := mapRowsForRecording(t, f); rows != 0 {
		t.Fatalf("projection rows after rerun enqueue = %d, want 0", rows)
	}
	if _, ok := f.current(CapabilityDiarization); ok {
		t.Fatal("the superseded run must not stay current after the rerun enqueue")
	}
	job2 := f.claim(out2.JobID)
	req2 := f.request(CapabilityDiarization, "proj-2", nil)
	res2 := f.result(req2, StatusSucceeded, []Event{{
		ID: "seg-0-proj-2", EventType: EventSpeakerSegment, StartMS: 0, EndMS: 800,
		Payload: map[string]any{"speaker": "SPEAKER_01", "source_kind": "unknown"},
	}})
	run2, err := f.audio.Commit(ctx, CommitInput{JobID: out2.JobID, LeaseToken: job2.LeaseToken, Result: res2, Now: time.Now()})
	if err != nil {
		t.Fatalf("Commit rerun: %v", err)
	}
	got = mapRowsForTurn(t, f, "t:2")
	if len(got) != 1 || got[0] != "diar:"+run2+":SPEAKER_01" {
		t.Fatalf("t:2 projection after rerun = %v, want [diar:%s:SPEAKER_01]", got, run2)
	}

	// A third generation that fails leaves the projection empty: the failed
	// attempt must not resurrect the previous run's labels either.
	out3 := f.enqueue(CapabilityDiarization, "proj-3", nil)
	if rows := mapRowsForRecording(t, f); rows != 0 {
		t.Fatalf("projection rows after third enqueue = %d, want 0", rows)
	}
	job3 := f.claim(out3.JobID)
	req3 := f.request(CapabilityDiarization, "proj-3", nil)
	res3 := f.result(req3, StatusFailed, nil)
	res3.Error = NewError(CodeModelUnavailable, false, "the pinned model is missing")
	if err := f.audio.FailResult(ctx, out3.JobID, job3.LeaseToken, res3, time.Now()); err != nil {
		t.Fatalf("FailResult: %v", err)
	}
	if rows := mapRowsForRecording(t, f); rows != 0 {
		t.Fatalf("projection rows after failed rerun = %d, want 0", rows)
	}
	var current any
	if err := f.db.QueryRow(`SELECT current_run_id FROM audio_analysis_heads WHERE recording_id=? AND capability=?`,
		f.recording, CapabilityDiarization).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != nil {
		t.Fatalf("head current_run_id = %v, want NULL after the failed rerun", current)
	}
}
