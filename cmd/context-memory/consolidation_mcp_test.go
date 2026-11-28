package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"recordingmcp/internal/app"
	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/consolidate"
	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
	"recordingmcp/internal/worker"
)

// seedConsolidationSession ingests one final segment plus one derived note so
// the conversation carries real consolidation sources. n selects a and b.
func seedConsolidationSession(t *testing.T, store *memory.Store, n int) string {
	t.Helper()
	ctx := context.Background()
	letter := string(rune('a' + n))
	conversationID := "consolidation-conv-" + letter
	start, end := int64(0), int64(1500)
	result := asrinput.Result{
		ContractVersion: asrinput.ContractVersion,
		Source: asrinput.Source{
			Provider: "provider-x", ProviderRequestID: "req-" + conversationID, DeviceID: "dev",
			RecordingID: "consolidation-rec-" + letter, ConversationID: conversationID,
			SegmentID: "seg-" + conversationID, SegmentOffsetMS: 0, SegmentDurationMS: 1500,
			TranscriptRevision: "rev-1", CompletionStatus: "final",
		},
		Turns: []asrinput.Turn{{
			ID: "t-1", OriginalIndex: 1, Text: "会议讨论跨会话归纳测试内容",
			LocalStartMS: &start, LocalEndMS: &end, GlobalStartMS: &start, GlobalEndMS: &end,
		}},
	}
	report, err := store.IngestTranscript(ctx, result)
	if err != nil {
		t.Fatal(err)
	}
	ann := memory.Annotations{
		ConversationID: report.ConversationID, Title: "归纳会话", RecordingID: report.RecordingID,
		AnnotationVersion: "v1", AnnotationBasis: "人工解释；未核实", Summary: "归纳讨论",
		Notes: []memory.NoteAnnotation{{
			ID: "note:consolidation-conv-" + letter, Kind: "observation",
			Summary:         "归纳来源笔记" + letter,
			EvidenceTurnIDs: []string{"seg-" + conversationID + "/rev-1/t-1"},
		}},
	}
	if err := store.ApplyAnnotations(ctx, report.ConversationID, "", ann); err != nil {
		t.Fatal(err)
	}
	return report.ConversationID
}

// newConsolidationEnv builds a server whose consolidation service is wired and
// returns the store, the service and the MCP client session.
func newConsolidationEnv(t *testing.T, readOnly bool) (*memory.Store, *consolidate.Service, *mcp.ClientSession, []string) {
	t.Helper()
	ctx := context.Background()
	store, err := memory.Open(filepath.Join(t.TempDir(), "consolidation-mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	conversations := []string{seedConsolidationSession(t, store, 0), seedConsolidationSession(t, store, 1)}
	svc := app.New(store, nil, nil, "")
	svc.Consolidations = consolidate.New(store, store.DB())
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := newServer(store, svc, nil, readOnly).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "consolidation-client", Version: "1"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clientSession.Close() })
	return store, svc.Consolidations, clientSession, conversations
}

func callConsolidationTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("%s returned a tool error: %+v", name, res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s structured content is not an object: %s", name, raw)
	}
	return out
}

func consolidationRequest(convs ...string) map[string]any {
	ids := []string{}
	ids = append(ids, convs...)
	return map[string]any{"scope": map[string]any{"kind": "conversation", "conversation_ids": ids}}
}

func runConsolidationJob(t *testing.T, store *memory.Store) {
	t.Helper()
	handler := &consolidate.Handler{DB: store.DB(), Store: store, Generator: consolidate.Synthetic{}, Model: "synthetic-consolidate"}
	job, err := process.Claim(context.Background(), store.DB(), process.ClaimOptions{WorkerID: "mcp-test", Stages: []string{"consolidate"}, Lease: time.Minute, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handler.Execute(context.Background(), *job); err != nil && !errors.Is(err, worker.ErrFinalized) {
		t.Fatalf("execute: %v", err)
	}
}

// TestConsolidationUnavailableByDefault proves nil svc.Consolidations fails
// closed: the tool is still registered but answers with an explicit
// unavailability error instead of an empty list masquerading as "no
// consolidations".
func TestConsolidationUnavailableByDefault(t *testing.T) {
	ctx := context.Background()
	store, err := memory.Open(filepath.Join(t.TempDir(), "no-consolidation.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := newServer(store, app.New(store, nil, nil, ""), nil, false).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()
	res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "list_consolidations", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("list_consolidations answered without a consolidation service: %+v", res.StructuredContent)
	}
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if !strings.Contains(text, "consolidations unavailable") {
		t.Fatalf("unexpected unavailability message: %s", text)
	}
}

// TestListConsolidationsMetadataOnly proves the no-id list form returns
// registration metadata and never a result body, and that a configured limit
// is honored at the wire level.
func TestListConsolidationsMetadataOnly(t *testing.T) {
	_, cs, session, conversations := newConsolidationEnv(t, false)
	ctx := context.Background()
	req, err := contextbriefScopeRequest(consolidationRequest(conversations...))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := consolidate.Create(ctx, serviceDB(cs), req, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	out := callConsolidationTool(t, session, "list_consolidations", map[string]any{"limit": 5})
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), `"result"`) || strings.Contains(string(raw), "归纳来源") {
		t.Fatalf("list leaked result body: %s", raw)
	}
	items, _ := out["consolidations"].([]any)
	if len(items) != 1 {
		t.Fatalf("list = %v, want exactly one registration", out["consolidations"])
	}
	entry, _ := items[0].(map[string]any)
	if !strings.HasPrefix(entry["id"].(string), "consolidation:") {
		t.Fatalf("list id = %v", entry["id"])
	}
	if entry["status"] == "" || entry["version"] == nil {
		t.Fatalf("list entry missing status/version: %v", entry)
	}
}

// TestListConsolidationsByIDRunsLiveCheck proves the id form re-verifies the
// snapshot at read time: empty before generation, ready with a proposed
// summary after the worker drains, stale with no body after a source change.
func TestListConsolidationsByIDRunsLiveCheck(t *testing.T) {
	store, _, session, conversations := newConsolidationEnv(t, false)
	ctx := context.Background()
	req, err := contextbriefScopeRequest(consolidationRequest(conversations...))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := consolidate.Create(ctx, store.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Empty state: no result, not stale.
	out := callConsolidationTool(t, session, "list_consolidations", map[string]any{"registration_id": reg.ID})
	entry := out
	if entry["status"] != "empty" || entry["stale"] == true || entry["result"] != nil {
		t.Fatalf("empty view = %v", entry)
	}

	// Enqueue through the real queue and drain it like a worker would.
	jobID, _, err := consolidate.Enqueue(ctx, store.DB(), store, reg.ID, "mcp-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if jobID == "" {
		t.Fatal("enqueue returned no job")
	}
	runConsolidationJob(t, store)

	out = callConsolidationTool(t, session, "list_consolidations", map[string]any{"registration_id": reg.ID})
	entry = out
	if entry["status"] != "ready" || entry["stale"] == true {
		t.Fatalf("ready view = %v", entry)
	}
	result, _ := entry["result"].(map[string]any)
	if result == nil {
		t.Fatalf("id view omitted result: %v", entry)
	}
	summaries, _ := result["summaries"].([]any)
	if len(summaries) != 1 {
		t.Fatalf("summaries = %v", result["summaries"])
	}
	first, _ := summaries[0].(map[string]any)
	if first["assertion_state"] != "proposed" {
		t.Fatalf("assertion_state = %v: model output is never confirmed", first["assertion_state"])
	}
	if result["model"] != "synthetic-consolidate" {
		t.Fatalf("model = %v", result["model"])
	}

	// Mutate a source note revision: the live check must hide the old body.
	if _, err := store.DB().Exec(`UPDATE notes SET annotation_version='v2' WHERE conversation_id=?`, conversations[0]); err != nil {
		t.Fatal(err)
	}
	out = callConsolidationTool(t, session, "list_consolidations", map[string]any{"registration_id": reg.ID})
	entry = out
	if entry["stale"] != true || entry["result"] != nil {
		t.Fatalf("stale view = %v, want stale without body", entry)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "合成归纳") {
		t.Fatalf("stale view leaked the old body: %s", raw)
	}
}

// TestListConsolidationsMissingIDIsError proves an unknown or deleted
// registration is a tool error, not an empty list.
func TestListConsolidationsMissingIDIsError(t *testing.T) {
	_, _, session, _ := newConsolidationEnv(t, false)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_consolidations", Arguments: map[string]any{"registration_id": "consolidation:missing0"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("unknown registration answered: %+v", res.StructuredContent)
	}
}

// TestListConsolidationsRegisteredInReadOnlyMode proves the only consolidation
// tool is read-only, stays registered under --read-only, and no consolidation
// write surface exists in either mode.
func TestListConsolidationsRegisteredInReadOnlyMode(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		_, _, session, _ := newConsolidationEnv(t, readOnly)
		tools, err := session.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tool := range tools.Tools {
			if tool.Name == "list_consolidations" {
				found = true
				if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
					t.Fatalf("list_consolidations is not marked read-only: %+v", tool.Annotations)
				}
			}
			switch tool.Name {
			case "create_consolidation", "get_consolidation", "update_consolidation",
				"delete_consolidation", "run_consolidation", "refresh_consolidation":
				t.Fatalf("consolidation write/sync tool registered: %s", tool.Name)
			}
		}
		if !found {
			t.Fatalf("list_consolidations not registered (read-only=%v)", readOnly)
		}
	}
}

// The protocol keeps oversized lists bounded and applies the documented
// default even when more than one page of registrations exists.
func TestListConsolidationsLimitClamp(t *testing.T) {
	_, cs, session, conversations := newConsolidationEnv(t, false)
	ctx := context.Background()
	req, err := contextbriefScopeRequest(consolidationRequest(conversations...))
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 102; i++ {
		req.MaxItems = i
		if _, err := consolidate.Create(ctx, serviceDB(cs), req, false, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	out := callConsolidationTool(t, session, "list_consolidations", map[string]any{"limit": 100000})
	items, _ := out["consolidations"].([]any)
	if len(items) != 100 {
		t.Fatalf("oversized limit returned %d registrations, want 100", len(items))
	}
	defaults := callConsolidationTool(t, session, "list_consolidations", map[string]any{})
	if items, _ := defaults["consolidations"].([]any); len(items) != 20 {
		t.Fatalf("default limit returned %d registrations, want 20", len(items))
	}
}

// contextbriefScopeRequest decodes the wire-shaped request map into the typed
// contextbrief.Request used by the service layer.
func contextbriefScopeRequest(m map[string]any) (contextbrief.Request, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return contextbrief.Request{}, err
	}
	var r contextbrief.Request
	if err := json.Unmarshal(raw, &r); err != nil {
		return contextbrief.Request{}, err
	}
	return r, nil
}

func serviceDB(s *consolidate.Service) *sql.DB { return s.DB }
