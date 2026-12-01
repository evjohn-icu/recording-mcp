package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"recordingmcp/internal/asrinput"
)

// Community-1 diarization feeds run-scoped anonymous speaker labels into the
// turn reads through the durable speaker_turn_map projection. These tests pin
// the conservative mapping contract before the implementation:
//
//   - the label is `diar:<run_id>:<label>`, so a rerun (new run id) can never
//     inherit a confirmed identity;
//   - only turns fully attributable to one diarization speaker are mapped:
//     cross-speaker turns, ambiguous overlap segments, <50% coverage and turns
//     without usable times stay unknown;
//   - turns that already carry an ASR speaker label are never mapped, so the
//     read layer never disagrees with itself about which label applies;
//   - the projection is visible in Query, GetItem, GetCurrentTurns,
//     evidence windows, search hits and the speaker-scoped filter;
//   - while a newer diarization generation is queued/running/failed, the old
//     labels disappear immediately and never carry identity across runs;
//   - forget removes the projection together with the recording.
//
// The projection rows are written by the diarization commit (audioanalysis)
// and by IngestTranscript (revision supersede / correction); refresh is
// triggered through the existing ingest API here and the audio tables are
// seeded with plain SQL so the tests stay at the storage contract level.

// diarSeg is one seeded speaker_segment event; times are in the analysed
// window clock and turn to recording clock by the run's start_ms.
type diarSeg struct {
	startMS    int64
	endMS      int64
	speaker    string
	sourceKind string
}

func diarLabel(runID, speaker string) string {
	return "diar:" + runID + ":" + speaker
}

func diarTurn(id string, index int, text string, start, end int64, speaker *string) asrinput.Turn {
	localStart, localEnd := start, end
	turn := asrinput.Turn{ID: id, OriginalIndex: index, Text: text,
		LocalStartMS: &localStart, LocalEndMS: &localEnd}
	if start >= 0 && end > start {
		globalStart, globalEnd := start, end
		turn.GlobalStartMS, turn.GlobalEndMS = &globalStart, &globalEnd
	} else {
		// A negative start encodes "no usable global time" for these fixtures.
		turn.LocalStartMS, turn.LocalEndMS = nil, nil
	}
	turn.SpeakerScopedID = speaker
	return turn
}

func whisperSegment(segment, revision string, offset int64, turns []asrinput.Turn) asrinput.Result {
	return asrinput.Result{
		ContractVersion: asrinput.ContractVersion,
		Source: asrinput.Source{
			Provider:           "whisper-test",
			ProviderRequestID:  "req-" + segment,
			DeviceID:           "device-diar",
			RecordingID:        "rec-diar-" + segment,
			ConversationID:     "conv-diar-" + segment,
			SegmentID:          segment,
			SegmentOffsetMS:    offset,
			SegmentDurationMS:  12000,
			TranscriptRevision: revision,
			CompletionStatus:   "final",
			RawEnvelope:        json.RawMessage(`{"vendor_extra":"kept"}`),
		},
		Turns:     turns,
		RawSource: json.RawMessage(`{"provider_payload":{"text":"synthetic"}}`),
	}
}

// seedDiarizationRun inserts the job, run, speaker_segment events and head of
// one diarization analysis. currentRun models the head state: true for a
// committed run, false for a superseding generation that is still queued or
// running.
func seedDiarizationRun(t *testing.T, s *Store, recordingID, runID, generation string, windowStartMS, windowEndMS int64, jobStatus string, currentRun bool, segs []diarSeg) {
	t.Helper()
	runStatus := "running"
	runActive := 0
	if currentRun {
		runStatus = "succeeded"
		runActive = 1
		jobStatus = "succeeded"
	}
	mustExec(t, s, `INSERT INTO processing_jobs(id,stage,input_snapshot_id,idempotency_key,status,priority,payload_json,max_attempts,attempt_count,available_at,created_at,updated_at)
		 VALUES(?,?,?,?,'succeeded',0,'{}',3,0,1,1,1)`, "job:"+runID, "audio_diarization", recordingID,
		"audio|"+recordingID+"|diarization|"+generation)
	// A queued/running generation keeps its job in the matching state.
	mustExec(t, s, `UPDATE processing_jobs SET status=? WHERE id=?`, jobStatus, "job:"+runID)
	mustExec(t, s, `INSERT INTO audio_analysis_runs(id,job_id,recording_id,source_audio_sha256,input_sha256,transcript_revision,source_attachment_ids_json,
		 source_snapshot_sha256,capability,start_ms,end_ms,model_id,model_revision,config_sha256,generation,status,active,result_json,created_at,updated_at)
		 VALUES(?,?,?,'`+strings.Repeat("a", 64)+`','`+strings.Repeat("a", 64)+`',NULL,'[]','','diarization',?,?,?,?,?,?,'`+runStatus+`',`+fmt.Sprint(runActive)+`,'{}',1,1)`,
		runID, "job:"+runID, recordingID, windowStartMS, windowEndMS, "pyannote", "community-1", strings.Repeat("b", 64), generation)
	for i, seg := range segs {
		payload, err := json.Marshal(map[string]any{"speaker": seg.speaker, "source_kind": seg.sourceKind})
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, s, `INSERT INTO audio_analysis_events(id,run_id,event_type,start_ms,end_ms,confidence,payload_json)
			 VALUES(?,?,'speaker_segment',?,?,NULL,?)`,
			fmt.Sprintf("ev:%s:%d", runID, i), runID, seg.startMS, seg.endMS, string(payload))
	}
	current := any(nil)
	if currentRun {
		current = runID
	}
	mustExec(t, s, `INSERT INTO audio_analysis_heads(recording_id,capability,desired_job_id,current_run_id) VALUES(?,'diarization',?,?)
		 ON CONFLICT(recording_id,capability) DO UPDATE SET desired_job_id=excluded.desired_job_id,current_run_id=excluded.current_run_id`,
		recordingID, "job:"+runID, current)
	// A newly enqueued generation invalidates the previous active run, exactly
	// like audioanalysis.EnqueueTx does.
	mustExec(t, s, `UPDATE audio_analysis_runs SET active=0,status='invalidated',updated_at=1
		 WHERE recording_id=? AND capability='diarization' AND id<>?`, recordingID, runID)
}

// seedTurnMapRows writes speaker_turn_map rows directly, simulating a
// projection that a superseded run left behind.
func seedTurnMapRows(t *testing.T, s *Store, recordingID, runID string, turnIDs []string, speaker string) {
	t.Helper()
	for _, turnID := range turnIDs {
		mustExec(t, s, `INSERT OR IGNORE INTO speaker_turn_map(run_id,recording_id,turn_id,speaker_scoped_id) VALUES(?,?,?,?)`,
			runID, recordingID, turnID, diarLabel(runID, speaker))
	}
}

// turnMapCount counts the projection rows of one recording or turn.
func turnMapCount(t *testing.T, s *Store, turnID string) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM speaker_turn_map WHERE turn_id=?`, turnID).Scan(&count); err != nil {
		t.Fatalf("speaker_turn_map: %v", err)
	}
	return count
}

// pageTurn returns one turn item of a page.
func pageTurn(page Page, turnID string) (Item, bool) {
	for _, item := range page.Items {
		if item.Kind == "turn" && item.ID == turnID {
			return item, true
		}
	}
	return Item{}, false
}

// turnLabel returns the effective speaker label of one turn in a page.
func turnLabel(page Page, turnID string) (string, bool) {
	item, found := pageTurn(page, turnID)
	if !found || item.SpeakerScopedID == nil {
		return "", found
	}
	return *item.SpeakerScopedID, true
}

// currentTurnIDs lists the current-revision turn rows of the recording in
// transcript order.
func currentTurnIDs(t *testing.T, s *Store, recordingID string) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT id FROM turns WHERE recording_id=? AND `+CurrentTurnPredicate("turns")+
		` ORDER BY (global_start_ms IS NULL),global_start_ms,id`, recordingID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDiarizationSpeakerLabelsProjectIntoTurnReads(t *testing.T) {
	s := openTempStore(t)
	ctx := context.Background()

	turns := []asrinput.Turn{
		diarTurn("utt-1", 1, "今天我们先讨论项目进度安排", 0, 2000, nil),
		diarTurn("utt-2", 2, "下午的会议需要提前准备材料", 2000, 4000, nil),
		diarTurn("utt-3", 3, "这一段有两个声音在同时讲话", 4000, 6000, nil),
		diarTurn("utt-4", 4, "最后请把结论写进会议纪要", 6000, 8000, nil),
	}
	first, err := s.IngestTranscript(ctx, whisperSegment("seg-a", "rev-1", 0, turns))
	if err != nil {
		t.Fatal(err)
	}
	recording := first.RecordingID

	// utt-1 and utt-4 belong to SPEAKER_00, utt-2 to SPEAKER_01, and utt-3 is
	// crossed by both labels, which must stay unknown.
	seedDiarizationRun(t, s, recording, "run-1", "gen-1", 0, 8000, "succeeded", true, []diarSeg{
		{startMS: 0, endMS: 1800, speaker: "SPEAKER_00", sourceKind: "unknown"},
		{startMS: 2200, endMS: 3800, speaker: "SPEAKER_01", sourceKind: "unknown"},
		{startMS: 4200, endMS: 4600, speaker: "SPEAKER_00", sourceKind: "unknown"},
		{startMS: 4650, endMS: 5900, speaker: "SPEAKER_01", sourceKind: "unknown"},
		{startMS: 6100, endMS: 7900, speaker: "SPEAKER_00", sourceKind: "unknown"},
	})

	// A revision supersede re-ingest refreshes the projection onto the new
	// revision's turns (the same trigger the diarization commit uses).
	v2 := whisperSegment("seg-a", "rev-2", 0, turns)
	v2.Source.SupersedesRevision = "rev-1"
	if _, err := s.IngestTranscript(ctx, v2); err != nil {
		t.Fatal(err)
	}

	current, err := s.Query(ctx, Query{RecordingID: recording, IncludeTurns: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	rev2 := func(name string) string { return stableKey("turn", recording, "seg-a/rev-2/"+name) }
	want := map[string]string{
		rev2("utt-1"): diarLabel("run-1", "SPEAKER_00"),
		rev2("utt-2"): diarLabel("run-1", "SPEAKER_01"),
		rev2("utt-3"): "",
		rev2("utt-4"): diarLabel("run-1", "SPEAKER_00"),
	}
	for id, label := range want {
		got, found := turnLabel(current, id)
		if !found {
			t.Fatalf("current turn %s missing from page", id)
		}
		if got != label {
			t.Errorf("turn %s speaker_scoped_id = %q, want %q", id, got, label)
		}
	}
	// The superseded revision keeps its audit page without projected labels:
	// the projection follows the current state only.
	audit, err := s.Query(ctx, Query{RecordingID: recording, IncludeTurns: true, IncludeStale: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	rev1 := stableKey("turn", recording, "seg-a/rev-1/utt-1")
	if got, found := turnLabel(audit, rev1); !found || got != "" {
		t.Errorf("stale turn label = %q (found=%v), want unknown", got, found)
	}

	// The speaker-scoped filter resolves the projected labels too.
	page, err := s.Query(ctx, Query{RecordingID: recording, SpeakerScopedID: diarLabel("run-1", "SPEAKER_00"), IncludeTurns: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if _, found := pageTurn(page, rev2("utt-1")); !found {
		t.Errorf("speaker filter missed utt-1")
	}
	if _, found := pageTurn(page, rev2("utt-4")); !found {
		t.Errorf("speaker filter missed utt-4")
	}
	if _, found := pageTurn(page, rev2("utt-2")); found {
		t.Errorf("speaker filter for SPEAKER_00 returned the SPEAKER_01 turn")
	}
	if _, found := pageTurn(page, rev2("utt-3")); found {
		t.Errorf("speaker filter returned the unknown turn")
	}

	// GetItem, GetCurrentTurns and the evidence window resolve the same label.
	item, err := s.GetItem(ctx, rev2("utt-2"), false)
	if err != nil {
		t.Fatal(err)
	}
	if item.Item.SpeakerScopedID == nil || *item.Item.SpeakerScopedID != diarLabel("run-1", "SPEAKER_01") {
		t.Fatalf("GetItem label = %v, want %s", item.Item.SpeakerScopedID, diarLabel("run-1", "SPEAKER_01"))
	}
	rows, missing, err := s.GetCurrentTurns(ctx, []string{rev2("utt-1"), rev2("utt-2"), rev2("utt-3"), rev2("utt-4")})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 || len(rows) != 4 {
		t.Fatalf("GetCurrentTurns rows=%d missing=%v, want 4/none", len(rows), missing)
	}
	gotRows := map[string]string{}
	for _, row := range rows {
		if row.SpeakerScopedID != nil {
			gotRows[row.ID] = *row.SpeakerScopedID
		}
	}
	if gotRows[rev2("utt-1")] != diarLabel("run-1", "SPEAKER_00") || gotRows[rev2("utt-3")] != "" {
		t.Fatalf("GetCurrentTurns labels = %v", gotRows)
	}
	ev, err := s.GetCurrentEvidenceContext(ctx, rev2("utt-2"), 1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range ev.Turns {
		wantLabel := want[turn.ID]
		gotLabel := ""
		if turn.SpeakerScopedID != nil {
			gotLabel = *turn.SpeakerScopedID
		}
		if gotLabel != wantLabel {
			t.Errorf("evidence turn %s label = %q, want %q", turn.ID, gotLabel, wantLabel)
		}
	}

	// A confirmed binding resolves the person on every consumer read.
	binding, err := s.ProposeSpeakerBinding(ctx, recording, diarLabel("run-1", "SPEAKER_00"), "rev-2", []string{rev2("utt-1")}, "review-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmSpeakerBinding(ctx, binding.ID, "person:alice", "local-web"); err != nil {
		t.Fatal(err)
	}
	confirmed, err := s.Query(ctx, Query{RecordingID: recording, IncludeTurns: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if found, person := turnPerson(confirmed, rev2("utt-1")); !found || person == nil || *person != "person:alice" {
		t.Fatalf("utt-1 person = %v (found=%v), want person:alice", person, found)
	}
	if found, person := turnPerson(confirmed, rev2("utt-2")); !found || person != nil {
		t.Fatalf("utt-2 person = %v, want nil (different speaker)", person)
	}
	search, err := s.SearchMemory(ctx, MemorySearch{Text: "会议纪要", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if found, person := searchHitPerson(search, rev2("utt-4")); !found || person == nil || *person != "person:alice" {
		t.Fatalf("search hit person = %v (found=%v), want person:alice", person, found)
	}
}

func TestDiarizationSpeakerAssignmentIsConservative(t *testing.T) {
	s := openTempStore(t)
	ctx := context.Background()

	asrLabel := "segment-01:speaker-0"
	turns := []asrinput.Turn{
		diarTurn("u-low", 1, "低覆盖率的一段语音内容", 500, 2500, nil),
		diarTurn("u-clean", 2, "干净的单说话人长句样例", 2500, 4500, nil),
		diarTurn("u-ambig", 3, "被歧义片段覆盖的一句话", 4500, 6500, nil),
		diarTurn("u-same", 4, "同一说话人的重叠分段", 6500, 8500, nil),
		diarTurn("u-notime", 5, "没有时间信息的转写句子", -1, -1, nil),
		diarTurn("u-asr", 6, "自带说话人标签的转写句子", 8500, 10500, &asrLabel),
	}
	first, err := s.IngestTranscript(ctx, whisperSegment("seg-b", "rev-1", 0, turns))
	if err != nil {
		t.Fatal(err)
	}
	recording := first.RecordingID

	// The analysed window starts at 500 ms of the recording clock, so every
	// event time is the recording time minus 500.
	seedDiarizationRun(t, s, recording, "run-1", "gen-1", 500, 10500, "succeeded", true, []diarSeg{
		// u-low 500-2500: SPEAKER_00 covers 500-1400 = 45% < 50% -> unknown.
		{startMS: 0, endMS: 900, speaker: "SPEAKER_00", sourceKind: "unknown"},
		// u-clean 2500-4500: covers 2600-4400 = 90% -> SPEAKER_00.
		{startMS: 2100, endMS: 3900, speaker: "SPEAKER_00", sourceKind: "unknown"},
		// u-ambig 4500-6500: clean coverage, but an ambiguous overlap segment
		// intersects the turn -> unknown.
		{startMS: 4100, endMS: 5900, speaker: "SPEAKER_00", sourceKind: "unknown"},
		{startMS: 5000, endMS: 5600, speaker: "SPEAKER_00", sourceKind: "ambiguous"},
		// u-same 6500-8500: two overlapping segments of the same label ->
		// the union is one speaker -> SPEAKER_01.
		{startMS: 6100, endMS: 7000, speaker: "SPEAKER_01", sourceKind: "unknown"},
		{startMS: 6900, endMS: 7900, speaker: "SPEAKER_01", sourceKind: "unknown"},
		// u-asr 8500-10500: full coverage, but the turn already carries an ASR
		// label and is never mapped.
		{startMS: 8050, endMS: 9950, speaker: "SPEAKER_00", sourceKind: "unknown"},
	})

	// Trigger the refresh through a supersede re-ingest.
	v2 := whisperSegment("seg-b", "rev-2", 0, turns)
	v2.Source.SupersedesRevision = "rev-1"
	if _, err := s.IngestTranscript(ctx, v2); err != nil {
		t.Fatal(err)
	}

	page, err := s.Query(ctx, Query{RecordingID: recording, IncludeTurns: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	rowID := func(name, revision string) string { return stableKey("turn", recording, "seg-b/"+revision+"/"+name) }
	cases := []struct {
		name string
		want string
	}{
		{"u-low", ""},
		{"u-clean", diarLabel("run-1", "SPEAKER_00")},
		{"u-ambig", ""},
		{"u-same", diarLabel("run-1", "SPEAKER_01")},
		{"u-notime", ""},
		{"u-asr", asrLabel},
	}
	for _, tc := range cases {
		got, found := turnLabel(page, rowID(tc.name, "rev-2"))
		if !found {
			t.Fatalf("turn %s missing", tc.name)
		}
		if got != tc.want {
			t.Errorf("turn %s label = %q, want %q", tc.name, got, tc.want)
		}
	}
	// The ASR-labelled turn never enters the projection.
	if count := turnMapCount(t, s, rowID("u-asr", "rev-2")); count != 0 {
		t.Errorf("u-asr has %d projection rows, want 0", count)
	}
	if count := turnMapCount(t, s, rowID("u-clean", "rev-2")); count != 1 {
		t.Errorf("u-clean has %d projection rows, want 1", count)
	}
	// Unknown attributions never write a row either.
	if count := turnMapCount(t, s, rowID("u-ambig", "rev-2")); count != 0 {
		t.Errorf("u-ambig has %d projection rows, want 0", count)
	}
}

func TestDiarizationSpeakersAreRunScoped(t *testing.T) {
	s := openTempStore(t)
	ctx := context.Background()

	turns := []asrinput.Turn{
		diarTurn("utt-1", 1, "重跑之后标签不能继承身份", 0, 2000, nil),
		diarTurn("utt-2", 2, "第二位说话人接话补充信息", 2000, 4000, nil),
	}
	first, err := s.IngestTranscript(ctx, whisperSegment("seg-c", "rev-1", 0, turns))
	if err != nil {
		t.Fatal(err)
	}
	recording := first.RecordingID
	seedDiarizationRun(t, s, recording, "run-1", "gen-1", 0, 4000, "succeeded", true, []diarSeg{
		{startMS: 0, endMS: 2000, speaker: "SPEAKER_00", sourceKind: "unknown"},
		{startMS: 2000, endMS: 4000, speaker: "SPEAKER_01", sourceKind: "unknown"},
	})
	v2 := whisperSegment("seg-c", "rev-2", 0, turns)
	v2.Source.SupersedesRevision = "rev-1"
	if _, err := s.IngestTranscript(ctx, v2); err != nil {
		t.Fatal(err)
	}
	rev2 := func(name string) string { return stableKey("turn", recording, "seg-c/rev-2/"+name) }

	label1 := diarLabel("run-1", "SPEAKER_00")
	binding, err := s.ProposeSpeakerBinding(ctx, recording, label1, "rev-2", []string{rev2("utt-1")}, "review-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmSpeakerBinding(ctx, binding.ID, "person:alice", "local-web"); err != nil {
		t.Fatal(err)
	}
	page, err := s.Query(ctx, Query{RecordingID: recording, IncludeTurns: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if found, person := turnPerson(page, rev2("utt-1")); !found || person == nil || *person != "person:alice" {
		t.Fatalf("run-1 identity = %v (found=%v), want person:alice", person, found)
	}

	// A rerun enqueues a new generation: the old run is invalidated, the head
	// moves and the projection must disappear immediately, before the new run
	// commits — even though stale rows may still exist.
	seedDiarizationRun(t, s, recording, "run-2", "gen-2", 0, 4000, "running", false, []diarSeg{
		{startMS: 0, endMS: 1800, speaker: "SPEAKER_00", sourceKind: "unknown"},
		{startMS: 2000, endMS: 4000, speaker: "SPEAKER_01", sourceKind: "unknown"},
	})
	// Simulate leftover rows of the invalidated run; the read must ignore them.
	seedTurnMapRows(t, s, recording, "run-1", currentTurnIDs(t, s, recording), "SPEAKER_00")
	page, err = s.Query(ctx, Query{RecordingID: recording, IncludeTurns: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{rev2("utt-1"), rev2("utt-2")} {
		if got, found := turnLabel(page, id); found && got != "" {
			t.Errorf("turn %s still shows %q while the new generation is queued", id, got)
		}
		if _, person := turnPerson(page, id); person != nil {
			t.Errorf("turn %s still resolves an identity while the new generation is queued", id)
		}
	}

	// The rerun commits: same label name, new run id, new scoped label. The
	// commit transaction itself is covered by the audioanalysis tests; here it
	// is simulated by finalising the run and the head before the refresh.
	mustExec(t, s, `UPDATE audio_analysis_runs SET status='succeeded',active=1,updated_at=1 WHERE id=?`, "run-2")
	mustExec(t, s, `UPDATE processing_jobs SET status='succeeded',updated_at=1 WHERE id=?`, "job:run-2")
	mustExec(t, s, `UPDATE audio_analysis_heads SET current_run_id=? WHERE recording_id=? AND capability='diarization'`, "run-2", recording)
	// The rev-3 re-ingest refreshes the projection onto the new revision.
	v3 := whisperSegment("seg-c", "rev-3", 0, turns)
	v3.Source.SupersedesRevision = "rev-2"
	if _, err := s.IngestTranscript(ctx, v3); err != nil {
		t.Fatal(err)
	}
	rev3 := func(name string) string { return stableKey("turn", recording, "seg-c/rev-3/"+name) }
	page, err = s.Query(ctx, Query{RecordingID: recording, IncludeTurns: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	label2 := diarLabel("run-2", "SPEAKER_00")
	if got, found := turnLabel(page, rev3("utt-1")); !found || got != label2 {
		t.Fatalf("rerun label = %q (found=%v), want %q", got, found, label2)
	}
	if _, person := turnPerson(page, rev3("utt-1")); person != nil {
		t.Fatalf("rerun inherited identity %v from the old run", person)
	}
	// The old binding stays in the audit log but is inert.
	bindings, err := s.ListSpeakerBindings(ctx, recording, label1)
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) == 0 || bindings[len(bindings)-1].Status != "confirmed" {
		t.Fatalf("run-1 binding history = %+v", bindings)
	}
	// Confirming the rerun's label is a fresh, unrelated decision.
	binding2, err := s.ProposeSpeakerBinding(ctx, recording, label2, "rev-3", []string{rev3("utt-1")}, "review-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmSpeakerBinding(ctx, binding2.ID, "person:alice", "local-web"); err != nil {
		t.Fatal(err)
	}
	page, err = s.Query(ctx, Query{RecordingID: recording, IncludeTurns: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if found, person := turnPerson(page, rev3("utt-1")); !found || person == nil || *person != "person:alice" {
		t.Fatalf("rerun identity = %v (found=%v), want person:alice after re-review", person, found)
	}
}

func TestSpeakerTurnMapRemovedOnForget(t *testing.T) {
	s := openTempStore(t)
	ctx := context.Background()

	turns := []asrinput.Turn{
		diarTurn("utt-1", 1, "遗忘之后投影必须一并删除", 0, 2000, nil),
	}
	first, err := s.IngestTranscript(ctx, whisperSegment("seg-d", "rev-1", 0, turns))
	if err != nil {
		t.Fatal(err)
	}
	recording := first.RecordingID
	seedDiarizationRun(t, s, recording, "run-1", "gen-1", 0, 2000, "succeeded", true, []diarSeg{
		{startMS: 0, endMS: 2000, speaker: "SPEAKER_00", sourceKind: "unknown"},
	})
	v2 := whisperSegment("seg-d", "rev-2", 0, turns)
	v2.Source.SupersedesRevision = "rev-1"
	if _, err := s.IngestTranscript(ctx, v2); err != nil {
		t.Fatal(err)
	}
	turnID := stableKey("turn", recording, "seg-d/rev-2/utt-1")
	if count := turnMapCount(t, s, turnID); count != 1 {
		t.Fatalf("projection rows before forget = %d, want 1", count)
	}

	request := ForgetRequest{Scope: "recording", RecordingID: recording}
	preview, err := s.PreviewForget(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request.ExpectedState = preview.ExpectedState
	if _, err := s.CommitForget(ctx, request); err != nil {
		t.Fatal(err)
	}
	if count := turnMapCount(t, s, turnID); count != 0 {
		t.Fatalf("projection rows after forget = %d, want 0", count)
	}
}
