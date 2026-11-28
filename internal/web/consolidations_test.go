package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/app"
	"recordingmcp/internal/consolidate"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
	"recordingmcp/internal/worker"
)

// consolidationEnv extends the default env with the consolidation service and a
// second current conversation so cross-session summaries can be produced by the
// synthetic generator without touching a real model.
func consolidationEnv(t *testing.T) *testEnv {
	t.Helper()
	env := newTestEnv(t, "")
	env.server.svc.Consolidations = consolidate.New(env.store, env.store.DB())
	for _, q := range []string{
		`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json) VALUES('conv:second','第二会话','','v1','','rec:second','sha','v1',1000,'{}','{}')`,
		`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,absolute_time_known) VALUES('rec:second','conv:second','synthetic','sha',1000,0)`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn:second','conv:second','rec:second',0,'第二会话中讨论了门禁项目进度','sha','v1','turn:second','{}')`,
		`INSERT INTO notes(id,conversation_id,kind,summary,topic_ids_json,claim_mode,interpretation_note,annotation_version) VALUES('note:second','conv:second','observation','第二会话来源','[]','inference','','v1')`,
		`INSERT INTO note_evidence(note_id,turn_id,ordinal) VALUES('note:second','turn:second',0)`,
	} {
		if _, err := env.store.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

// twoConversationScope is the JSON body fragment for a registration scope that
// spans both conversations in the fixture.
func twoConversationScope(env *testEnv) string {
	return `{"scope":{"kind":"conversation","conversation_ids":["` + env.convID + `","conv:second"]}}`
}

// runConsolidationJob claims one queued consolidate job and executes it with the
// synthetic generator, mirroring what the worker would do.
func runConsolidationJob(t *testing.T, store *memory.Store) {
	t.Helper()
	job, err := process.Claim(context.Background(), store.DB(), process.ClaimOptions{WorkerID: "web-test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if job == nil {
		t.Fatal("no consolidate job was claimable")
	}
	_, err = (&consolidate.Handler{DB: store.DB(), Store: store, Generator: consolidate.Synthetic{}, Model: "synthetic-consolidate"}).Execute(context.Background(), *job)
	if !errors.Is(err, worker.ErrFinalized) {
		t.Fatal(err)
	}
}

func itoa64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func createConsolidation(t *testing.T, env *testEnv, body string) consolidate.View {
	t.Helper()
	status, data := env.do(t, http.MethodPost, "/api/consolidations", body, nil)
	if status != http.StatusCreated {
		t.Fatalf("create failed: %d %s", status, data)
	}
	var view consolidate.View
	if err := json.Unmarshal(data, &view); err != nil {
		t.Fatalf("create response is not a view: %s", data)
	}
	return view
}

func TestConsolidationEndpointsDisabledWithoutService(t *testing.T) {
	env := newTestEnv(t, "")
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/consolidations", ""},
		{http.MethodPost, "/api/consolidations", `{"request":{}}`},
		{http.MethodGet, "/api/consolidations/consolidation:x", ""},
		{http.MethodPatch, "/api/consolidations/consolidation:x", `{"auto_maintain":true,"consent":true,"expected_version":1}`},
		{http.MethodPost, "/api/consolidations/consolidation:x/refresh", `{"request_id":"r","consent":true}`},
		{http.MethodDelete, "/api/consolidations/consolidation:x?expected_version=1", ""},
	} {
		status, data := env.do(t, tc.method, tc.path, tc.body, nil)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: got %d want 503 (%s)", tc.method, tc.path, status, data)
		}
		if e := decodeError(t, data); e.Code != "consolidation_disabled" {
			t.Fatalf("%s %s: unexpected code %q", tc.method, tc.path, e.Code)
		}
	}
}

func TestConsolidationCreateValidationAndIdempotency(t *testing.T) {
	env := consolidationEnv(t)
	scope := twoConversationScope(env)

	if status, data := env.do(t, http.MethodPost, "/api/consolidations", `{"request":`, nil); status != http.StatusBadRequest {
		t.Fatalf("invalid json: got %d want 400 (%s)", status, data)
	}
	// Enabling automatic maintenance is an explicit, revocable consent.
	status, data := env.do(t, http.MethodPost, "/api/consolidations", `{"request":`+scope+`,"auto_maintain":true}`, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("auto without consent: got %d want 400 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != "consent_required" {
		t.Fatalf("unexpected code %q", e.Code)
	}
	// Scope validation errors surface as 400 with the brief message.
	status, data = env.do(t, http.MethodPost, "/api/consolidations", `{"request":{"scope":{"kind":"conversation"}}}`, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("empty scope: got %d want 400 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != app.CodeValidationFailed || !strings.Contains(e.Message, "conversation scope") {
		t.Fatalf("scope error not surfaced: %s", data)
	}

	view := createConsolidation(t, env, `{"request":`+scope+`}`)
	if !strings.HasPrefix(view.ID, "consolidation:") || view.Version != 1 || view.AutoMaintain || view.Status != "empty" {
		t.Fatalf("unexpected created view: %+v", view)
	}
	if view.Result != nil || view.Stale {
		t.Fatalf("fresh registration must not carry a result: %+v", view)
	}

	duplicate := createConsolidation(t, env, `{"request":`+scope+`}`)
	if duplicate.ID != view.ID {
		t.Fatalf("same request must reuse the registration: %s vs %s", duplicate.ID, view.ID)
	}

	status, data = env.do(t, http.MethodGet, "/api/consolidations", "", nil)
	if status != http.StatusOK {
		t.Fatalf("list failed: %d %s", status, data)
	}
	var page struct {
		Consolidations []consolidate.View `json:"consolidations"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatalf("list response: %s", data)
	}
	if len(page.Consolidations) != 1 || page.Consolidations[0].ID != view.ID {
		t.Fatalf("list did not return the registration: %s", data)
	}
	// List is metadata only: never a result body, never summary text.
	if bytes.Contains(data, []byte(`"result"`)) || bytes.Contains(data, []byte(`"summaries"`)) || bytes.Contains(data, []byte("合成归纳")) {
		t.Fatalf("list leaked result body: %s", data)
	}

	status, data = env.do(t, http.MethodGet, "/api/consolidations?limit=nope", "", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("bad limit: got %d want 400 (%s)", status, data)
	}
}

func TestConsolidationCurrentHidesBodyWhenSourcesChange(t *testing.T) {
	env := consolidationEnv(t)
	view := createConsolidation(t, env, `{"request":`+twoConversationScope(env)+`}`)

	status, data := env.do(t, http.MethodPost, "/api/consolidations/"+view.ID+"/refresh", `{"request_id":"manual-1","consent":true}`, nil)
	if status != http.StatusOK {
		t.Fatalf("refresh failed: %d %s", status, data)
	}
	var enqueued struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &enqueued); err != nil || enqueued.JobID == "" || enqueued.Status != "queued" {
		t.Fatalf("refresh response: %s", data)
	}
	runConsolidationJob(t, env.store)

	status, data = env.do(t, http.MethodGet, "/api/consolidations/"+view.ID, "", nil)
	if status != http.StatusOK {
		t.Fatalf("get failed: %d %s", status, data)
	}
	var current consolidate.View
	if err := json.Unmarshal(data, &current); err != nil {
		t.Fatalf("get response: %s", data)
	}
	if current.Stale || current.Result == nil || current.Status != "ready" {
		t.Fatalf("expected ready unstale result: %+v", current)
	}
	if len(current.Result.Summaries) != 1 || current.Result.Summaries[0].AssertionState != "proposed" {
		t.Fatalf("summaries must stay proposed: %+v", current.Result.Summaries)
	}
	if current.Model != "synthetic-consolidate" || current.Result.Model != "synthetic-consolidate" {
		t.Fatalf("model not reported: %+v", current)
	}
	if !bytes.Contains(data, []byte("合成归纳")) {
		t.Fatalf("summary text missing: %s", data)
	}

	// The registered note changes version: the stored body must disappear
	// immediately on read, before any maintenance run.
	if _, err := env.store.DB().Exec(`UPDATE notes SET annotation_version='v2' WHERE id='note:second'`); err != nil {
		t.Fatal(err)
	}
	status, data = env.do(t, http.MethodGet, "/api/consolidations/"+view.ID, "", nil)
	if status != http.StatusOK {
		t.Fatalf("get after change failed: %d %s", status, data)
	}
	var changed consolidate.View
	if err := json.Unmarshal(data, &changed); err != nil {
		t.Fatalf("get response: %s", data)
	}
	if !changed.Stale || changed.StaleReason != "sources_changed" || changed.Result != nil {
		t.Fatalf("stale view must hide the body: %+v", changed)
	}
	if bytes.Contains(data, []byte("合成归纳")) || bytes.Contains(data, []byte(`"result"`)) {
		t.Fatalf("stale view leaked the old body: %s", data)
	}

	// Deleting with a stale expected version conflicts; the correct one removes.
	// The generation commit bumped the version, so read the live one first.
	status, data = env.do(t, http.MethodGet, "/api/consolidations/"+view.ID, "", nil)
	if err := json.Unmarshal(data, &changed); err != nil {
		t.Fatalf("get response: %s", data)
	}
	status, data = env.do(t, http.MethodDelete, "/api/consolidations/"+view.ID+"?expected_version=99", "", nil)
	if status != http.StatusConflict {
		t.Fatalf("delete wrong version: got %d want 409 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != "version_conflict" {
		t.Fatalf("unexpected code %q", e.Code)
	}
	status, data = env.do(t, http.MethodDelete, "/api/consolidations/"+view.ID+"?expected_version="+itoa64(changed.Version), "", nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete failed: %d %s", status, data)
	}
	status, data = env.do(t, http.MethodGet, "/api/consolidations/"+view.ID, "", nil)
	if status != http.StatusNotFound {
		t.Fatalf("deleted registration: got %d want 404 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != app.CodeNotFound {
		t.Fatalf("unexpected code %q", e.Code)
	}
}

func TestConsolidationRefreshIdempotencyConflictsAndAutoToggle(t *testing.T) {
	env := consolidationEnv(t)
	view := createConsolidation(t, env, `{"request":`+twoConversationScope(env)+`}`)
	refreshPath := "/api/consolidations/" + view.ID + "/refresh"

	status, data := env.do(t, http.MethodPost, refreshPath, `{"request_id":"manual-1"}`, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("refresh without consent: got %d want 400 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != "consent_required" {
		t.Fatalf("unexpected code %q", e.Code)
	}
	if status, data = env.do(t, http.MethodPost, refreshPath, `{"request_id":"","consent":true}`, nil); status != http.StatusBadRequest {
		t.Fatalf("blank request_id: got %d want 400 (%s)", status, data)
	}

	status, data = env.do(t, http.MethodPost, refreshPath, `{"request_id":"manual-1","consent":true}`, nil)
	if status != http.StatusOK {
		t.Fatalf("refresh failed: %d %s", status, data)
	}
	var first struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &first); err != nil {
		t.Fatalf("refresh response: %s", data)
	}
	// The same request id replays the same job while unchanged.
	status, data = env.do(t, http.MethodPost, refreshPath, `{"request_id":"manual-1","consent":true}`, nil)
	if status != http.StatusOK {
		t.Fatalf("replayed refresh failed: %d %s", status, data)
	}
	var replay struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &replay); err != nil || replay.JobID != first.JobID {
		t.Fatalf("same request id must return the same job: %s", data)
	}
	runConsolidationJob(t, env.store)

	// After the source changed, replaying the same request id with a new
	// snapshot is a conflict, never a silent overwrite.
	if _, err := env.store.DB().Exec(`UPDATE notes SET annotation_version='v2' WHERE id='note:second'`); err != nil {
		t.Fatal(err)
	}
	status, data = env.do(t, http.MethodPost, refreshPath, `{"request_id":"manual-1","consent":true}`, nil)
	if status != http.StatusConflict {
		t.Fatalf("replayed refresh after change: got %d want 409 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != "request_conflict" {
		t.Fatalf("unexpected code %q", e.Code)
	}

	patchPath := "/api/consolidations/" + view.ID
	status, data = env.do(t, http.MethodPatch, patchPath, `{"auto_maintain":true,"expected_version":1}`, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("auto toggle without consent: got %d want 400 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != "consent_required" {
		t.Fatalf("unexpected code %q", e.Code)
	}
	status, data = env.do(t, http.MethodPatch, patchPath, `{"auto_maintain":true,"consent":true,"expected_version":99}`, nil)
	if status != http.StatusConflict {
		t.Fatalf("wrong expected version: got %d want 409 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != "version_conflict" {
		t.Fatalf("unexpected code %q", e.Code)
	}
	// The generation commit moved the version; read the live one and flip the
	// auto-maintain switch on top of it.
	status, data = env.do(t, http.MethodGet, "/api/consolidations/"+view.ID, "", nil)
	var live consolidate.View
	if err := json.Unmarshal(data, &live); err != nil {
		t.Fatalf("get response: %s", data)
	}
	expectedVersion := live.Version
	enableBody := `{"auto_maintain":true,"consent":true,"expected_version":` + itoa64(expectedVersion) + `}`
	status, data = env.do(t, http.MethodPatch, patchPath, enableBody, nil)
	if status != http.StatusOK {
		t.Fatalf("auto toggle failed: %d %s", status, data)
	}
	var updated consolidate.View
	if err := json.Unmarshal(data, &updated); err != nil {
		t.Fatalf("patch response: %s", data)
	}
	if !updated.AutoMaintain || updated.Version != expectedVersion+1 {
		t.Fatalf("unexpected patched view: %+v", updated)
	}
	// Disabling is allowed without consent, but only from the live version.
	status, data = env.do(t, http.MethodPatch, patchPath, `{"auto_maintain":false,"expected_version":`+itoa64(expectedVersion)+`}`, nil)
	if status != http.StatusConflict {
		t.Fatalf("stale version must conflict: got %d want 409 (%s)", status, data)
	}
	status, data = env.do(t, http.MethodPatch, patchPath, `{"auto_maintain":false,"expected_version":`+itoa64(updated.Version)+`}`, nil)
	if status != http.StatusOK {
		t.Fatalf("disable toggle failed: %d %s", status, data)
	}
	if err := json.Unmarshal(data, &updated); err != nil {
		t.Fatalf("patch response: %s", data)
	}
	if updated.AutoMaintain || updated.Version != expectedVersion+2 {
		t.Fatalf("unexpected disabled view: %+v", updated)
	}
}

func TestConsolidationRoutesAreSessionAndCSRFProtected(t *testing.T) {
	env := consolidationEnv(t)
	status, data := env.do(t, http.MethodPost, "/api/consolidations", `{}`, func(r *http.Request) {
		r.Header.Del("X-CSRF-Token")
	})
	if status != http.StatusForbidden {
		t.Fatalf("missing csrf: got %d want 403 (%s)", status, data)
	}
	if e := decodeError(t, data); e.Code != app.CodeCSRFRejected {
		t.Fatalf("unexpected code %q", e.Code)
	}
	if resp := env.raw(t, http.MethodGet, "/api/consolidations/consolidation:x", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read: got %d want 401", resp.StatusCode)
	}
}
