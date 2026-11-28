package consolidate

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
	"recordingmcp/internal/worker"
)

func fixture(t *testing.T) (*memory.Store, contextbrief.Request) {
	t.Helper()
	s, err := memory.Open(filepath.Join(t.TempDir(), "consolidate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, id := range []string{"a", "b"} {
		for _, q := range []string{
			`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json) VALUES('` + id + `','synthetic','','v1','','r` + id + `','sha','v1',1000,'{}','{}')`,
			`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,absolute_time_known) VALUES('r` + id + `','` + id + `','synthetic','sha',1000,0)`,
			`INSERT INTO turns(id,conversation_id,recording_id,segment_index,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('t` + id + `','` + id + `','r` + id + `',0,'合成门禁项目讨论` + id + `','sha','v1','t` + id + `','{}')`,
			`INSERT INTO notes(id,conversation_id,kind,summary,topic_ids_json,claim_mode,interpretation_note,annotation_version) VALUES('n` + id + `','` + id + `','observation','合成来源` + id + `','[]','inference','','v1')`,
			`INSERT INTO note_evidence(note_id,turn_id,ordinal) VALUES('n` + id + `','t` + id + `',0)`,
		} {
			if _, err = s.DB().Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	return s, contextbrief.Request{Scope: contextbrief.Scope{Kind: "conversation", ConversationIDs: []string{"a", "b"}}}
}
func execute(t *testing.T, s *memory.Store, id, request string, g Generator) {
	t.Helper()
	_, _, err := Enqueue(t.Context(), s.DB(), s, id, request, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	job, err := process.Claim(t.Context(), s.DB(), process.ClaimOptions{WorkerID: "test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&Handler{DB: s.DB(), Store: s, Generator: g, Model: "synthetic-consolidate"}).Execute(t.Context(), *job)
	if !errors.Is(err, worker.ErrFinalized) {
		t.Fatal(err)
	}
}
func TestConsolidateEndToEndSynthetic(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	execute(t, s, r.ID, "manual", Synthetic{})
	v, err := Current(t.Context(), s, s.DB(), r.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != "ready" || v.Stale || v.Version != 2 || v.Result == nil || len(v.Result.Summaries) != 1 || v.Result.Summaries[0].AssertionState != "proposed" {
		t.Fatalf("view=%+v", v)
	}
	r, err = UpdateAutoMaintain(t.Context(), s.DB(), r.ID, true, v.Version, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`UPDATE notes SET annotation_version='v2' WHERE id='na'`); err != nil {
		t.Fatal(err)
	}
	v, err = Current(t.Context(), s, s.DB(), r.ID, time.Now())
	if err != nil || !v.Stale || v.Result != nil {
		t.Fatalf("stale=%+v err=%v", v, err)
	}
	jobs, err := ScanAuto(t.Context(), s.DB(), s, time.Now(), 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("scan=%v %v", jobs, err)
	}
}
func TestConsolidateListNeverReturnsBody(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	execute(t, s, r.ID, "manual", Synthetic{})
	rows, err := List(t.Context(), s.DB(), 100)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), `"result"`) || strings.Contains(string(b), "合成来源") {
		t.Fatalf("list leaks body: %s", b)
	}
}

type countingGenerator struct{ calls int }

func (g *countingGenerator) Summarize(context.Context, string, []string) ([]SummaryDraft, string, error) {
	g.calls++
	return nil, "test", nil
}
func TestConsolidateRejectsSingleConversation(t *testing.T) {
	s, req := fixture(t)
	req.Scope.ConversationIDs = []string{"a"}
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g := &countingGenerator{}
	execute(t, s, r.ID, "single", g)
	v, err := Current(t.Context(), s, s.DB(), r.ID, time.Now())
	if err != nil || g.calls != 0 || v.Stale || v.Status != "empty" || v.Version != 2 {
		t.Fatalf("view=%+v calls=%d error=%v", v, g.calls, err)
	}
}
