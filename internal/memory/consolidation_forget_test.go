package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/process"
)

func seedConsolidation(t *testing.T, s *Store, conversation, turn string) string {
	t.Helper()
	_, err := s.DB().Exec(`INSERT INTO consolidations(id,request_json,result_snapshot_id,result_json,result_fingerprint,model,created_at,updated_at) VALUES('related',json_object('scope',json_object('kind','conversation','conversation_ids',json_array(?))),'old','{"summaries":[{"text":"private synthetic copy"}]}','fingerprint','test',1,1),('unrelated','{"scope":{"kind":"conversation","conversation_ids":["other"]}}','other','{"summaries":[{"text":"unrelated copy"}]}','other','test',1,1)`, conversation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`INSERT INTO consolidation_sources(registration_id,kind,source_id,source_version,conversation_id) VALUES('related','turn',?,'v1',?)`, turn, conversation); err != nil {
		t.Fatal(err)
	}
	job, _, err := process.Enqueue(context.Background(), s.DB(), process.Spec{Stage: "consolidate", InputSnapshotID: "cross-session", IdempotencyKey: "forget-consolidation", PayloadJSON: `{"registration_id":"related","request_id":"request"}`}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`INSERT INTO consolidation_requests(registration_id,request_id,payload_sha256,job_id,status,created_at,updated_at) VALUES('related','request','private-digest',?,'pending',1,1)`, job); err != nil {
		t.Fatal(err)
	}
	return job
}
func TestForgetScrubsCrossSessionConsolidations(t *testing.T) {
	s := openTempStore(t)
	tr, ann := synthetic()
	if _, err := s.Import(t.Context(), tr, ann, "synthetic.wav", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	turn := turnKey(ann.RecordingID, "seg01-turn0002")
	jobID := seedConsolidation(t, s, ann.ConversationID, turn)
	job, err := process.Claim(t.Context(), s.DB(), process.ClaimOptions{WorkerID: "test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	req := ForgetRequest{Scope: "turn", TurnID: turn}
	preview, err := s.PreviewForget(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.ExpectedState = preview.ExpectedState
	if _, err = s.CommitForget(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var raw, fingerprint, snapshot, model string
	var version int
	if err = s.DB().QueryRow(`SELECT result_json,result_fingerprint,result_snapshot_id,model,version FROM consolidations WHERE id='related'`).Scan(&raw, &fingerprint, &snapshot, &model, &version); err != nil {
		t.Fatal(err)
	}
	if raw != "" || fingerprint != "" || snapshot != "" || model != "" || version != 2 {
		t.Fatalf("forgotten result remains: %q %q %q %q %d", raw, fingerprint, snapshot, model, version)
	}
	var n int
	if err = s.DB().QueryRow(`SELECT count(*) FROM consolidation_sources WHERE registration_id='related'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("manifest %d %v", n, err)
	}
	var status, digest string
	if err = s.DB().QueryRow(`SELECT status,payload_sha256 FROM consolidation_requests WHERE registration_id='related'`).Scan(&status, &digest); err != nil || status != "cancelled" || digest != "" {
		t.Fatalf("request %s %s %v", status, digest, err)
	}
	persisted, err := process.Get(t.Context(), s.DB(), jobID)
	if err != nil || persisted.Status != "cancelled" || persisted.PayloadJSON != "{}" {
		t.Fatalf("job=%+v err=%v", persisted, err)
	}
	if err = process.Complete(t.Context(), s.DB(), job.ID, job.LeaseToken, "resurrected", time.Now()); err == nil {
		t.Fatal("forgotten lease resurrected result")
	}
	if err = s.DB().QueryRow(`SELECT result_json FROM consolidations WHERE id='unrelated'`).Scan(&raw); err != nil || !strings.Contains(raw, "unrelated copy") {
		t.Fatalf("unrelated registration lost: %s %v", raw, err)
	}
}
func TestForgetPreviewDetectsConsolidationChanges(t *testing.T) {
	s := openTempStore(t)
	tr, ann := synthetic()
	if _, err := s.Import(t.Context(), tr, ann, "synthetic.wav", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	turn := turnKey(ann.RecordingID, "seg01-turn0002")
	seedConsolidation(t, s, ann.ConversationID, turn)
	req := ForgetRequest{Scope: "turn", TurnID: turn}
	preview, err := s.PreviewForget(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.ExpectedState = preview.ExpectedState
	if _, err = s.DB().Exec(`UPDATE consolidations SET version=version+1 WHERE id='related'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CommitForget(t.Context(), req); err == nil {
		t.Fatal("forget accepted preview before consolidation update")
	}
}
func TestSuppressNoteScrubsConsolidationResult(t *testing.T) {
	s := openTempStore(t)
	report, err := s.IngestTranscript(t.Context(), sampleResult("seg-consolidate", "rev-1", 0))
	if err != nil {
		t.Fatal(err)
	}
	ann := Annotations{ConversationID: report.ConversationID, Title: "Synthetic consolidation", AnnotationVersion: "v1", Notes: []NoteAnnotation{{ID: "suppress", Kind: "suggestion", Summary: "synthetic", EvidenceTurnIDs: []string{"seg-consolidate/rev-1/utt-1"}}}}
	if err = s.ApplyAnnotations(t.Context(), report.ConversationID, "", ann); err != nil {
		t.Fatal(err)
	}
	var note, turn string
	if err = s.DB().QueryRow(`SELECT n.id,e.turn_id FROM notes n JOIN note_evidence e ON e.note_id=n.id WHERE n.conversation_id=?`, report.ConversationID).Scan(&note, &turn); err != nil {
		t.Fatal(err)
	}
	seedConsolidation(t, s, report.ConversationID, turn)
	if _, err = s.DB().Exec(`UPDATE consolidation_sources SET kind='note',source_id=? WHERE registration_id='related'`, note); err != nil {
		t.Fatal(err)
	}
	if err = s.SuppressNote(t.Context(), report.ConversationID, note, "v1"); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err = s.DB().QueryRow(`SELECT result_json FROM consolidations WHERE id='related'`).Scan(&raw); err != nil || raw != "" {
		t.Fatalf("suppressed result remains: %s %v", raw, err)
	}
}

func TestForgetTurnScopeLeavesUnrelatedConsolidation(t *testing.T) {
	s := openTempStore(t)
	tr, ann := synthetic()
	if _, err := s.Import(t.Context(), tr, ann, "synthetic.wav", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	forgotten := turnKey(ann.RecordingID, "seg01-turn0002")
	retained := turnKey(ann.RecordingID, "seg01-turn0001")
	seedConsolidation(t, s, ann.ConversationID, retained)
	req := ForgetRequest{Scope: "turn", TurnID: forgotten}
	preview, err := s.PreviewForget(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.ExpectedState = preview.ExpectedState
	if _, err = s.CommitForget(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	var body string
	var version, sources int
	if err = s.DB().QueryRow(`SELECT result_json,version FROM consolidations WHERE id='related'`).Scan(&body, &version); err != nil {
		t.Fatal(err)
	}
	if err = s.DB().QueryRow(`SELECT count(*) FROM consolidation_sources WHERE registration_id='related' AND source_id=?`, retained).Scan(&sources); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "private synthetic copy") || version != 1 || sources != 1 {
		t.Fatalf("unrelated same-conversation result changed: %s version=%d sources=%d", body, version, sources)
	}
}
