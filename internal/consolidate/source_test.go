package consolidate

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/process"
	"recordingmcp/internal/worker"
)

func TestConsolidateSnapshotManifestMatchesBrief(t *testing.T) {
	s, req := fixture(t)
	if _, err := s.DB().Exec(`INSERT INTO memory_links(id,from_kind,from_id,to_kind,to_id,relation,reason,evidence_turn_ids_json,confidence,status,created_at) VALUES('conflict','turn','ta','turn','tb','contradiction','synthetic conflict','["ta","tb"]',0.8,'proposed',1)`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := contextbrief.BuildSnapshot(t.Context(), tx, req)
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	brief, err := contextbrief.Build(t.Context(), s, req)
	if err != nil || brief.SnapshotID != snap.Result.SnapshotID {
		t.Fatalf("snapshot differs: %v", err)
	}
	raw, _ := json.Marshal(snap.Sources)
	if strings.Contains(string(raw), "合成来源") || strings.Contains(string(raw), "合成门禁") {
		t.Fatalf("manifest contains body: %s", raw)
	}
	if len(snap.Sources) != 5 {
		t.Fatalf("manifest omitted final sources: %+v", snap.Sources)
	}
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	execute(t, s, r.ID, "link", Synthetic{})
	var before string
	for _, ref := range snap.Sources {
		if ref.Kind == "link" {
			before = ref.SourceVersion
		}
	}
	if _, err = s.DB().Exec(`UPDATE memory_links SET reason='edited contradiction' WHERE id='conflict'`); err != nil {
		t.Fatal(err)
	}
	tx, err = s.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := contextbrief.BuildSnapshot(t.Context(), tx, req)
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	var after string
	for _, ref := range changed.Sources {
		if ref.Kind == "link" {
			after = ref.SourceVersion
		}
	}
	if before == "" || before == after || changed.Result.SnapshotID == snap.Result.SnapshotID {
		t.Fatal("in-place link edit did not change snapshot and source version")
	}
	view, err := Current(t.Context(), s, s.DB(), r.ID, time.Now())
	if err != nil || !view.Stale || view.Result != nil {
		t.Fatalf("old contradiction remains current: %+v %v", view, err)
	}
}
func TestConsolidateRejectsLinkOnlyTwoConversation(t *testing.T) {
	s, req := fixture(t)
	req.Scope.ConversationIDs = []string{"a"}
	if _, err := s.DB().Exec(`INSERT INTO memory_links(id,from_kind,from_id,to_kind,to_id,relation,reason,evidence_turn_ids_json,confidence,status,created_at) VALUES('conflict','turn','ta','turn','ta','contradiction','single synthetic conflict','["ta"]',0.8,'proposed',1)`); err != nil {
		t.Fatal(err)
	}
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g := &countingGenerator{}
	execute(t, s, r.ID, "single-link", g)
	v, err := Current(t.Context(), s, s.DB(), r.ID, time.Now())
	if err != nil || g.calls != 0 || v.Stale || v.Status != "empty" {
		t.Fatalf("link fabricated a second conversation: %+v calls=%d %v", v, g.calls, err)
	}
}
func TestConsolidateDropsAllInvalidEvidence(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	execute(t, s, r.ID, "invalid-all", callbackGenerator{run: func(string, []string) ([]SummaryDraft, string, error) {
		return []SummaryDraft{{Text: "invented", EvidenceEntryIDs: []string{"unknown"}}}, "test", nil
	}})
	v, err := Current(t.Context(), s, s.DB(), r.ID, time.Now())
	if err != nil || v.Stale || v.Status != "ready" || v.Result == nil || len(v.Result.Summaries) != 0 || v.Result.DroppedInvalid != 1 {
		t.Fatalf("invalid-only result=%+v %v", v, err)
	}
	var sources int
	if err = s.DB().QueryRow(`SELECT count(*) FROM consolidation_sources WHERE registration_id=?`, r.ID).Scan(&sources); err != nil || sources != 0 {
		t.Fatalf("empty result retained manifest: %d %v", sources, err)
	}
	found := false
	for _, gap := range v.Result.Gaps {
		if gap.Kind == "no_valid_summaries" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing invalid-only gap")
	}
}
func TestConsolidateStaleJobCompletesOnce(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = Enqueue(t.Context(), s.DB(), s, r.ID, "stale", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	before, err := Get(t.Context(), s.DB(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`UPDATE notes SET annotation_version='v2' WHERE id='na'`); err != nil {
		t.Fatal(err)
	}
	job, err := process.Claim(t.Context(), s.DB(), process.ClaimOptions{WorkerID: "test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	generator := &countingGenerator{}
	h := &Handler{DB: s.DB(), Store: s, Generator: generator}
	_, err = h.Execute(t.Context(), *job)
	if !errors.Is(err, worker.ErrFinalized) {
		t.Fatal(err)
	}
	after, err := Get(t.Context(), s.DB(), r.ID)
	if err != nil || generator.calls != 0 || after.Version != before.Version || after.LastEnqueuedFingerprint != before.LastEnqueuedFingerprint {
		t.Fatalf("stale job mutated registration: %+v %v", after, err)
	}
	persisted, err := process.Get(t.Context(), s.DB(), job.ID)
	if err != nil || persisted.Status != "succeeded" || persisted.AttemptCount != 1 {
		t.Fatalf("stale job retried: %+v %v", persisted, err)
	}
}
func TestConsolidateFailedAutoJobDoesNotBlock(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	jobs, err := ScanAuto(t.Context(), s.DB(), s, now, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("initial: %v %v", jobs, err)
	}
	job, err := process.Claim(t.Context(), s.DB(), process.ClaimOptions{WorkerID: "test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err = process.Fail(t.Context(), s.DB(), job.ID, job.LeaseToken, `{"error":"synthetic"}`, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	req.MaxItems = 41
	if _, err = Create(t.Context(), s.DB(), req, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	next := now.Add(time.Minute)
	jobs, err = ScanAuto(t.Context(), s.DB(), s, next, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("failed job blocked other registration or retried: %v %v", jobs, err)
	}
	var checked int64
	if err = s.DB().QueryRow(`SELECT auto_checked_at FROM consolidations WHERE id=?`, r.ID).Scan(&checked); err != nil || checked != next.UnixMilli() {
		t.Fatalf("failed cursor stalled: %d %v", checked, err)
	}
}
