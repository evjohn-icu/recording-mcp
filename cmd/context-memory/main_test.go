package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"recordingmcp/internal/app"
	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/contextbuild"
	"recordingmcp/internal/memory"
)

func TestMCPToolsExposeQueryAndConversationMemory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tr := memory.Transcript{AudioFileName: "test.wav", DurationSeconds: 1}
	tr.Coverage.EndMS = 1000
	tr.Turns = []memory.Turn{{ID: "turn-1", SegmentIndex: 1, SegmentStartMS: 0, SegmentEndMS: 1000, Text: "同步设备文件", GlobalStartMS: nil, GlobalEndMS: nil, SpeakerScopedID: nil}}
	a := memory.Annotations{ConversationID: "conv:mcp", RecordingID: "rec:mcp", Title: "设备体验", Summary: "讨论设备同步", AnnotationBasis: "人工解释，未核实", Topics: []memory.TopicAnnotation{{ID: "topic:sync", Title: "同步"}}, Notes: []memory.NoteAnnotation{{ID: "note:sync", Kind: "suggestion", TopicIDs: []string{"topic:sync"}, Summary: "提出同步建议", EvidenceTurnIDs: []string{"turn-1"}}}, TurnTopics: []memory.TurnTopicAnnotation{{TurnID: "turn-1", TopicIDs: []string{"topic:sync"}}}}
	if _, err = store.Import(ctx, tr, a, "test.wav", strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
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
	tools, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "query_context" {
			b, _ := json.Marshal(tool.InputSchema)
			var schema map[string]any
			_ = json.Unmarshal(b, &schema)
			props, _ := schema["properties"].(map[string]any)
			if props["query"] == nil {
				t.Fatalf("query missing from input schema: %s", b)
			}
		}
	}
	// The registered tool list is exercised by the CallTool checks below; only
	// the query_context input contract is asserted here.
	res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "query_context", Arguments: map[string]any{"query": "同步", "include_turns": true, "limit": 10}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("query_context rejected query input: %+v", res.Content)
	}
	if res.StructuredContent == nil {
		t.Fatal("query_context omitted structured content")
	}
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"list_highlights", map[string]any{"recording_id": "rec:mcp"}},
		{"build_context_brief", map[string]any{"scope": map[string]any{"kind": "conversation", "conversation_ids": []string{"conv:mcp"}}}},
	} {
		out, e := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: call.name, Arguments: call.args})
		if e != nil || out == nil || out.IsError || out.StructuredContent == nil {
			t.Fatalf("%s: %v %+v", call.name, e, out)
		}
	}
	conv, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "get_conversation_context", Arguments: map[string]any{"conversation_id": "conv:mcp"}})
	if err != nil || conv.IsError {
		t.Fatalf("get_conversation_context: %v %+v", err, conv)
	}
}

// TestGetCurrentContextProjectsSeededMemory seeds one note and one topic
// directly and asserts the projected object kind/status over MCP, so the
// tool's input contract and the projection output shape are exercised at the
// wire level.
func TestGetCurrentContextProjectsSeededMemory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "current.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db := store.DB()
	seed := []string{
		`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json) VALUES('conv:cc','计划','','v1','', 'rec:cc','sha','tv',1000,'{}','{}')`,
		`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,recording_started_at,absolute_time_known) VALUES('rec:cc','conv:cc','f','sha',1000,'2026-03-01T09:00:00+08:00',1)`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn:cc','conv:cc','rec:cc',0,1000,2000,NULL,NULL,'讨论搬家计划','sha','rev-1','turn:cc','{}')`,
		`INSERT INTO topics(id,title) VALUES('topic:cc','搬家')`,
		`INSERT INTO topic_conversations(topic_id,conversation_id) VALUES('topic:cc','conv:cc')`,
		`INSERT INTO notes(id,conversation_id,kind,summary,topic_ids_json,claim_mode,interpretation_note,annotation_version) VALUES('note:cc','conv:cc','intention','计划搬去珠海定居','["topic:cc"]','inference','','v1')`,
		`INSERT INTO note_evidence(note_id,turn_id,ordinal) VALUES('note:cc','turn:cc',0)`,
	}
	for _, stmt := range seed {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v: %v", stmt, err)
		}
	}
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

	res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "get_current_context", Arguments: map[string]any{"kinds": []string{"commitment"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("get_current_context rejected input: %+v", res.Content)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var result struct {
		Experimental bool `json:"experimental"`
		Objects      []struct {
			ID              string   `json:"id"`
			Kind            string   `json:"kind"`
			Status          string   `json:"status"`
			Summary         string   `json:"summary"`
			Confidence      float64  `json:"confidence"`
			EvidenceTurnIDs []string `json:"evidence_turn_ids"`
		} `json:"objects"`
		Conflicts []map[string]any `json:"conflicts"`
	}
	if err := json.Unmarshal(b, &result); err != nil {
		t.Fatalf("decode result %s: %v", b, err)
	}
	if !result.Experimental || len(result.Objects) != 1 {
		t.Fatalf("objects = %s", b)
	}
	obj := result.Objects[0]
	if obj.ID != "note:cc" || obj.Kind != "commitment" {
		t.Fatalf("object = %+v", obj)
	}
	if obj.Status != "proposed" {
		t.Fatalf("object status = %q, want proposed: derived commitments are never auto-confirmed", obj.Status)
	}
	if len(obj.EvidenceTurnIDs) != 1 || obj.EvidenceTurnIDs[0] != "turn:cc" {
		t.Fatalf("evidence = %v", obj.EvidenceTurnIDs)
	}

	// An unknown kind must be rejected with the documented error.
	bad, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "get_current_context", Arguments: map[string]any{"kinds": []string{"truth"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !bad.IsError {
		t.Fatalf("unknown kind accepted: %+v", bad.StructuredContent)
	}
}

// TestGetCurrentContextPinnedScopeIsNotWidened proves the query pass narrows
// inside the caller's explicit conversation scope instead of replacing it: a
// query that also matches another conversation must not pull that
// conversation's objects into the answer.
func TestGetCurrentContextPinnedScopeIsNotWidened(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "scope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db := store.DB()
	seed := []string{
		`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json) VALUES('conv:in','In','','v1','','rec:in','sha','tv',1000,'{}','{}')`,
		`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json) VALUES('conv:out','Out','','v1','','rec:out','sha','tv',1000,'{}','{}')`,
		`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,recording_started_at,absolute_time_known) VALUES('rec:in','conv:in','f','sha',1000,'2026-03-01T09:00:00+08:00',1)`,
		`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,recording_started_at,absolute_time_known) VALUES('rec:out','conv:out','f','sha',1000,'2026-03-01T09:00:00+08:00',1)`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn:in','conv:in','rec:in',0,1000,2000,NULL,NULL,'氛围灯方案讨论','sha','rev-1','turn:in','{}')`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn:out','conv:out','rec:out',0,1000,2000,NULL,NULL,'氛围灯方案讨论','sha','rev-1','turn:out','{}')`,
		`INSERT INTO topics(id,title) VALUES('topic:in','灯')`,
		`INSERT INTO topics(id,title) VALUES('topic:out','灯')`,
		`INSERT INTO notes(id,conversation_id,kind,summary,topic_ids_json,claim_mode,interpretation_note,annotation_version) VALUES('note:in','conv:in','intention','计划装氛围灯','["topic:in"]','inference','','v1')`,
		`INSERT INTO notes(id,conversation_id,kind,summary,topic_ids_json,claim_mode,interpretation_note,annotation_version) VALUES('note:out','conv:out','intention','计划装氛围灯','["topic:out"]','inference','','v1')`,
		`INSERT INTO note_evidence(note_id,turn_id,ordinal) VALUES('note:in','turn:in',0)`,
		`INSERT INTO note_evidence(note_id,turn_id,ordinal) VALUES('note:out','turn:out',0)`,
	}
	for _, stmt := range seed {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v: %v", stmt, err)
		}
	}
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

	res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "get_current_context", Arguments: map[string]any{
		"query":           "氛围灯方案讨论",
		"conversation_id": "conv:in",
		"kinds":           []string{"commitment"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("get_current_context rejected input: %+v", res.Content)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var result struct {
		Objects []struct {
			ID              string   `json:"id"`
			ConversationIDs []string `json:"conversation_ids"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(b, &result); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	if len(result.Objects) == 0 {
		t.Fatalf("no objects returned: %s", b)
	}
	for _, obj := range result.Objects {
		for _, cid := range obj.ConversationIDs {
			if cid != "conv:in" {
				t.Fatalf("pinned conversation scope widened to %q: %s", cid, b)
			}
		}
		if obj.ID == "note:out" {
			t.Fatalf("out-of-scope object returned under a pinned conversation: %s", b)
		}
	}
}

// TestGetCurrentContextReportsNoHitsUnderPinnedScope pins the no-hits signal:
// a pinned conversation populates coverage even when nothing matched, so the
// tool must key the no_retrieval_hits entry on the item list instead — while
// still returning the pinned conversation's projection.
func TestGetCurrentContextReportsNoHitsUnderPinnedScope(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "nohits.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db := store.DB()
	seed := []string{
		`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json) VALUES('conv:only','Only','','v1','','rec:only','sha','tv',1000,'{}','{}')`,
		`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,recording_started_at,absolute_time_known) VALUES('rec:only','conv:only','f','sha',1000,'2026-03-01T09:00:00+08:00',1)`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn:only','conv:only','rec:only',0,1000,2000,NULL,NULL,'季度复盘的结论','sha','rev-1','turn:only','{}')`,
		`INSERT INTO notes(id,conversation_id,kind,summary,topic_ids_json,claim_mode,interpretation_note,annotation_version) VALUES('note:only','conv:only','intention','计划下季度扩编','[]','inference','','v1')`,
		`INSERT INTO note_evidence(note_id,turn_id,ordinal) VALUES('note:only','turn:only',0)`,
	}
	for _, stmt := range seed {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v: %v", stmt, err)
		}
	}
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

	res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "get_current_context", Arguments: map[string]any{
		"query":           "完全不相关的词条",
		"conversation_id": "conv:only",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("get_current_context rejected input: %+v", res.Content)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var result struct {
		Objects    []map[string]any `json:"objects"`
		Unresolved []struct {
			Reason string `json:"reason"`
			Detail string `json:"detail"`
		} `json:"unresolved"`
	}
	if err := json.Unmarshal(b, &result); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	reported := false
	for _, u := range result.Unresolved {
		if u.Reason == "no_retrieval_hits" {
			reported = true
			if u.Detail == "" {
				t.Fatalf("no_retrieval_hits entry has no detail: %s", b)
			}
		}
	}
	if !reported {
		t.Fatalf("query with no hits was not reported: %s", b)
	}
	if len(result.Objects) == 0 {
		t.Fatalf("pinned conversation projection was dropped: %s", b)
	}
}

func TestNeutralIngestAnnotateAndTrackCoverageOverMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "flow.db"))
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
	tools, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"ingest_transcript": false, "get_processing_status": false, "apply_annotations": false, "get_annotation_history": false}
	for _, tool := range tools.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
			b, _ := json.Marshal(tool.InputSchema)
			var schema map[string]any
			_ = json.Unmarshal(b, &schema)
			if schema["properties"] == nil {
				t.Fatalf("%s has no explicit properties: %s", tool.Name, b)
			}
		}
	}
	for n, found := range want {
		if !found {
			t.Fatalf("missing tool %s", n)
		}
	}
	input := IngestInput{ContractVersion: asrinput.ContractVersion, Source: IngestSourceInput{Provider: "synthetic-provider", ProviderRequestID: "req-1", DeviceID: "device-1", ConversationID: "conversation-1", RecordingID: "recording-1", SegmentID: "segment-1", SegmentDurationMS: 1000, TranscriptRevision: "rev-1", CompletionStatus: "final", RawEnvelope: map[string]any{"synthetic": true}}, Turns: []IngestTurnInput{{ID: "turn-1", OriginalIndex: 1, Text: "The blue folder is on the desk.", SpeakerScopedID: ptr("speaker-1")}}, RawSource: map[string]any{"synthetic_final": true}}
	call := func(name string, args any) *mcp.CallToolResult {
		t.Helper()
		b, _ := json.Marshal(args)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		r, e := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: m})
		if e != nil {
			t.Fatalf("%s call: %v", name, e)
		}
		if r.IsError {
			if len(r.Content) > 0 {
				t.Fatalf("%s error %T: %#v", name, r.Content[0], r.Content[0])
			}
			t.Fatalf("%s error", name)
		}
		return r
	}
	ingest := call("ingest_transcript", input)
	var report memory.IngestReport
	b, _ := json.Marshal(ingest.StructuredContent)
	if err = json.Unmarshal(b, &report); err != nil {
		t.Fatal(err)
	}
	if !report.Inserted || report.Turns != 1 || report.AnalysisStatus != "pending" {
		t.Fatalf("unexpected ingest result: %+v", report)
	}
	transcript := call("query_context", memory.Query{ConversationID: report.ConversationID, IncludeTurns: true, Query: "blue folder"})
	b, _ = json.Marshal(transcript.StructuredContent)
	var rawPage memory.Page
	_ = json.Unmarshal(b, &rawPage)
	if rawPage.Total != 1 || rawPage.Items[0].Kind != "turn" || rawPage.Items[0].Content != "The blue folder is on the desk." {
		t.Fatalf("original utterance unavailable: %+v", rawPage)
	}
	if rawPage.Items[0].SpeakerEntityID != nil {
		t.Fatalf("speaker identity must remain unconfirmed: %+v", rawPage.Items[0])
	}
	status := call("get_processing_status", StatusInput{ConversationID: report.ConversationID})
	var ps memory.ProcessingStatus
	b, _ = json.Marshal(status.StructuredContent)
	_ = json.Unmarshal(b, &ps)
	if ps.OriginalTurns != 1 || ps.UnclassifiedTurns != 1 {
		t.Fatalf("bad initial coverage: %+v", ps)
	}
	conversation := call("get_conversation_context", ConversationInput{ConversationID: report.ConversationID})
	b, _ = json.Marshal(conversation.StructuredContent)
	var conversationResult ConversationResult
	_ = json.Unmarshal(b, &conversationResult)
	if conversationResult.Processing.OriginalTurns != 1 || conversationResult.Processing.UnclassifiedTurns != 1 || len(conversationResult.Topics.Topics) != 0 {
		t.Fatalf("conversation response does not expose incomplete processing coverage: %+v", conversationResult)
	}
	originalID := "segment-1/rev-1/turn-1"
	call("apply_annotations", ApplyAnnotationsInput{ConversationID: report.ConversationID, ExpectedVersion: "", AnnotationVersion: "ann-1", Title: "Synthetic discussion", Topics: []memory.TopicAnnotation{{ID: "topic:desk", Title: "Desk"}}, Notes: []memory.NoteAnnotation{{ID: "note:folder", Kind: "observation", TopicIDs: []string{"topic:desk"}, Summary: "A folder was mentioned on the desk", EvidenceTurnIDs: []string{originalID}}}})
	status = call("get_processing_status", StatusInput{ConversationID: report.ConversationID})
	b, _ = json.Marshal(status.StructuredContent)
	_ = json.Unmarshal(b, &ps)
	if ps.TopicLinkedTurns != 1 || ps.UnclassifiedTurns != 0 {
		t.Fatalf("bad annotated coverage: %+v", ps)
	}
	q := call("query_context", memory.Query{ConversationID: report.ConversationID, Query: "folder"})
	b, _ = json.Marshal(q.StructuredContent)
	var page memory.Page
	_ = json.Unmarshal(b, &page)
	if page.Total != 1 || page.Items[0].Kind != "observation" || page.Items[0].Summary != "A folder was mentioned on the desk" {
		t.Fatalf("query did not return annotation/evidence: %+v", page)
	}
	detail := call("get_context_item", ItemInput{ID: page.Items[0].ID})
	b, _ = json.Marshal(detail.StructuredContent)
	var itemDetail memory.ItemDetail
	_ = json.Unmarshal(b, &itemDetail)
	if len(itemDetail.Evidence) != 1 || itemDetail.Evidence[0].Content != "The blue folder is on the desk." {
		t.Fatalf("annotation evidence did not resolve to original turn: %+v", itemDetail)
	}
	h := call("get_annotation_history", HistoryInput{ConversationID: report.ConversationID})
	b, _ = json.Marshal(h.StructuredContent)
	var history HistoryResult
	_ = json.Unmarshal(b, &history)
	if len(history.Revisions) != 2 || !history.Revisions[1].Current || history.Revisions[1].Version != "ann-1" {
		t.Fatalf("bad history: %+v", history)
	}
	call("apply_annotations", ApplyAnnotationsInput{ConversationID: report.ConversationID, ExpectedVersion: "ann-1", AnnotationVersion: "ann-2", Title: "Synthetic discussion revised", Topics: []memory.TopicAnnotation{{ID: "topic:desk", Title: "Desk"}}, Notes: []memory.NoteAnnotation{{ID: "note:folder", Kind: "observation", TopicIDs: []string{"topic:desk"}, Summary: "A folder was mentioned on the desk", EvidenceTurnIDs: []string{originalID}}}})
	h = call("get_annotation_history", HistoryInput{ConversationID: report.ConversationID})
	b, _ = json.Marshal(h.StructuredContent)
	_ = json.Unmarshal(b, &history)
	if len(history.Revisions) != 3 || history.Revisions[1].Version != "ann-1" || history.Revisions[1].Current || !history.Revisions[2].Current || history.Revisions[2].Version != "ann-2" {
		t.Fatalf("old revision not preserved: %+v", history)
	}
	other := input
	other.Source.Provider = "synthetic-other"
	other.Source.ProviderRequestID = "req-other"
	other.Source.DeviceID = "device-other"
	other.Source.RecordingID = "recording-other"
	other.Source.SegmentID = "segment-other"
	other.Turns = []IngestTurnInput{{ID: "turn-other", OriginalIndex: 1, Text: "A second synthetic utterance."}}
	r2 := call("ingest_transcript", other)
	b, _ = json.Marshal(r2.StructuredContent)
	var report2 memory.IngestReport
	_ = json.Unmarshal(b, &report2)
	if !report2.Inserted || report2.ConversationID == report.ConversationID {
		t.Fatalf("second neutral provider was not independently ingested: %+v", report2)
	}
}

func ptr(s string) *string { return &s }

func TestRetrievalToolsOverMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "retrieval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(store, app.New(store, nil, nil, ""), nil, false).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	page, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_conversations", Arguments: map[string]any{"started_after": "2024-01-01T00:00:00Z", "limit": 5}})
	if err != nil {
		t.Fatal(err)
	}
	if page.IsError {
		t.Fatalf("list_conversations rejected valid input: %+v", page.Content)
	}
	var cp memory.ConversationPage
	b, _ := json.Marshal(page.StructuredContent)
	if err = json.Unmarshal(b, &cp); err != nil {
		t.Fatal(err)
	}
	if len(cp.Items) != 0 || cp.NextCursor != "" {
		t.Fatalf("empty database should list no conversations: %+v", cp)
	}

	ev, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_evidence_context", Arguments: map[string]any{"turn_id": "missing-turn"}})
	if err != nil {
		t.Fatal(err)
	}
	if !ev.IsError {
		t.Fatal("get_evidence_context accepted an unknown turn")
	}

	sr, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "search_memory", Arguments: map[string]any{"text": "   "}})
	if err != nil {
		t.Fatal(err)
	}
	if !sr.IsError {
		t.Fatal("search_memory accepted blank text")
	}

	bad, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_conversations", Arguments: map[string]any{"started_after": "not-a-time"}})
	if err != nil {
		t.Fatal(err)
	}
	if !bad.IsError {
		t.Fatal("list_conversations accepted a malformed timestamp")
	}
}

func TestMCPReplayPreservesRawProviderNumbers(t *testing.T) {
	ctx := context.Background()
	store, err := memory.Open(filepath.Join(t.TempDir(), "replay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	input := asrinput.Result{ContractVersion: asrinput.ContractVersion, Source: asrinput.Source{Provider: "synthetic", ProviderRequestID: "r", DeviceID: "d", RecordingID: "rec", ConversationID: "conv", SegmentID: "s", SegmentDurationMS: 1000, TranscriptRevision: "v1", CompletionStatus: "final", RawEnvelope: json.RawMessage(`{"z":9007199254740993,"a":true}`)}, Turns: []asrinput.Turn{{ID: "t", OriginalIndex: 1, Text: "Synthetic evidence"}}, RawSource: json.RawMessage(`{"z":9007199254740993,"a":{"second":2,"first":1}}`)}
	if _, err = store.IngestTranscript(ctx, input); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(store, app.New(store, nil, nil, ""), nil, false).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	input.Source.RawEnvelope = json.RawMessage(`{"a":true,"z":9007199254740993}`)
	input.RawSource = json.RawMessage(`{"a":{"first":1,"second":2},"z":9007199254740993}`)
	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "ingest_transcript", Arguments: input})
	if err != nil {
		t.Fatal(err)
	}
	if r.IsError {
		t.Fatalf("same semantic input rejected: %+v", r.Content)
	}
	var report memory.IngestReport
	b, _ := json.Marshal(r.StructuredContent)
	if err = json.Unmarshal(b, &report); err != nil {
		t.Fatal(err)
	}
	if report.Inserted {
		t.Fatal("replay inserted duplicate")
	}
	input.RawSource = json.RawMessage(`{"a":{"first":1,"second":2},"z":9007199254740992}`)
	r, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "ingest_transcript", Arguments: input})
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsError {
		t.Fatal("changed large integer silently accepted")
	}
}

func TestMemoryLinkToolsOverMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "links.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec(`INSERT INTO topics(id,title) VALUES('topic-1','先去本地营业厅问模板'),('topic-2','再去深圳营业厅办销户')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(
		`INSERT INTO memory_links(id, from_kind, from_id, to_kind, to_id, relation, reason, evidence_turn_ids_json, confidence, status, model, created_at)
		 VALUES('link:test','topic','topic-1','topic','topic-2','follow_up','先问模板再办业务','["turn-1"]',0.85,'proposed','curator',1700000000000)`); err != nil {
		t.Fatal(err)
	}

	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(store, app.New(store, nil, nil, ""), nil, false).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	decode := func(t *testing.T, res *mcp.CallToolResult, out any) {
		t.Helper()
		if res.IsError {
			t.Fatalf("tool rejected valid input: %+v", res.Content)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}

	var list MemoryLinkList
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_memory_links", Arguments: map[string]any{"status": "proposed"}})
	if err != nil {
		t.Fatal(err)
	}
	decode(t, res, &list)
	if len(list.Links) != 1 {
		t.Fatalf("proposed links = %d, want 1", len(list.Links))
	}
	link := list.Links[0]
	if link.LinkID != "link:test" || link.Status != "proposed" || link.Relation != "follow_up" {
		t.Fatalf("link = %+v", link)
	}
	if link.FromTitle != "先去本地营业厅问模板" || link.ToTitle != "再去深圳营业厅办销户" {
		t.Errorf("titles = %q -> %q, want seeded topic titles", link.FromTitle, link.ToTitle)
	}
	if len(link.EvidenceTurnIDs) != 1 || link.EvidenceTurnIDs[0] != "turn-1" {
		t.Errorf("evidence = %v, want [turn-1]", link.EvidenceTurnIDs)
	}

	// Filters: an unrelated topic yields nothing, a non-status value is refused.
	var empty MemoryLinkList
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_memory_links", Arguments: map[string]any{"topic_id": "topic-9"}})
	if err != nil {
		t.Fatal(err)
	}
	decode(t, res, &empty)
	if len(empty.Links) != 0 {
		t.Fatalf("links for unknown topic = %+v, want none", empty.Links)
	}
	badStatus, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_memory_links", Arguments: map[string]any{"status": "reviewed"}})
	if err != nil {
		t.Fatal(err)
	}
	if !badStatus.IsError {
		t.Fatal("list_memory_links accepted an unknown status")
	}

	// Confirming is idempotent and persists.
	for i := 0; i < 2; i++ {
		var reviewed MemoryLinkView
		res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "review_memory_link", Arguments: map[string]any{"link_id": "link:test", "action": "confirm"}})
		if err != nil {
			t.Fatal(err)
		}
		decode(t, res, &reviewed)
		if reviewed.Status != "confirmed" {
			t.Fatalf("review %d status = %q, want confirmed", i, reviewed.Status)
		}
	}
	var stored string
	if err := store.DB().QueryRow(`SELECT status FROM memory_links WHERE id = 'link:test'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "confirmed" {
		t.Fatalf("persisted status = %q, want confirmed", stored)
	}

	badAction, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "review_memory_link", Arguments: map[string]any{"link_id": "link:test", "action": "merge"}})
	if err != nil {
		t.Fatal(err)
	}
	if !badAction.IsError {
		t.Fatal("review_memory_link accepted an unknown action")
	}
	missing, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "review_memory_link", Arguments: map[string]any{"link_id": "link:missing", "action": "confirm"}})
	if err != nil {
		t.Fatal(err)
	}
	if !missing.IsError {
		t.Fatal("review_memory_link accepted an unknown link id")
	}
}

// TestReadOnlyServerExposesOnlyReadTools proves the curator trust boundary:
// with --read-only the server registers exactly the read tools and the write
// tools are not callable.
func TestReadOnlyServerExposesOnlyReadTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "ro.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(store, app.New(store, nil, nil, ""), nil, true).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "ro-client", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool, len(tools.Tools))
	for _, tool := range tools.Tools {
		got[tool.Name] = true
	}
	wantRead := []string{
		"query_context", "get_conversation_context", "get_context_item", "list_topics",
		"get_processing_status", "get_annotation_history", "list_conversations",
		"get_evidence_context", "search_memory", "build_context", "get_current_context",
		"list_memory_links", "get_speaker_projection", "list_speaker_bindings",
		"list_highlights", "build_context_brief", "get_decision_trail",
		"list_consolidations",
	}
	if len(got) != len(wantRead) {
		t.Fatalf("read-only server exposes %d tools %v, want %d", len(got), got, len(wantRead))
	}
	for _, name := range wantRead {
		if !got[name] {
			t.Fatalf("read-only server missing read tool %s", name)
		}
	}
	for _, name := range []string{"ingest_transcript", "apply_annotations", "review_memory_link", "propose_speaker_binding", "review_speaker_binding"} {
		if got[name] {
			t.Fatalf("read-only server exposed write tool %s", name)
		}
		res, callErr := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if callErr == nil && res != nil && !res.IsError {
			t.Fatalf("read-only server executed write tool %s", name)
		}
	}
}

// TestBuildContextToolSmoke exercises the registered build_context tool over a
// real ingested segment plus a derived note: the package must carry items,
// evidence, coverage, gaps, the degradation marker and the trace, with the
// exact wire field names of the experimental contract.
func TestBuildContextToolSmoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "build-context.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	speaker := "speaker-1"
	start, end := int64(10), int64(900)
	result := asrinput.Result{
		ContractVersion: asrinput.ContractVersion,
		Source: asrinput.Source{
			Provider: "synthetic-provider", ProviderRequestID: "req-bc-1",
			DeviceID: "device-bc", RecordingID: "rec-bc", ConversationID: "conv-bc",
			SegmentID: "seg-bc-1", SegmentOffsetMS: 0, SegmentDurationMS: 1000,
			TranscriptRevision: "rev-1", CompletionStatus: "final",
		},
		Turns: []asrinput.Turn{{
			ID: "utt-1", OriginalIndex: 1, Text: "设备同步已经完成，固件需要升级",
			LocalStartMS: &start, LocalEndMS: &end, GlobalStartMS: &start, GlobalEndMS: &end,
			SpeakerScopedID: &speaker,
		}},
	}
	report, err := store.IngestTranscript(ctx, result)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAnnotations(ctx, report.ConversationID, "", memory.Annotations{
		ConversationID: report.ConversationID, AnnotationVersion: "manual-1", Title: "设备同步",
		Topics: []memory.TopicAnnotation{{ID: "topic:sync", Title: "同步"}},
		Notes: []memory.NoteAnnotation{{
			ID: "note:sync", Kind: "observation", TopicIDs: []string{"topic:sync"},
			Summary: "设备同步完成，固件仍待升级", EvidenceTurnIDs: []string{"seg-bc-1/rev-1/utt-1"},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(store, app.New(store, nil, nil, ""), nil, false).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "build_context", Arguments: map[string]any{
		"purpose": "check device sync status", "query": "同步", "include_raw_evidence": true, "max_items": 5,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				t.Fatalf("build_context rejected valid input: %s", tc.Text)
			}
		}
		t.Fatalf("build_context rejected valid input: %#v", res.Content)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"items", "evidence", "coverage", "gaps", "truncated", "degraded", "degrade_reason", "trace"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("build_context result missing %q: %s", key, b)
		}
	}
	var pkg contextbuild.Package
	if err := json.Unmarshal(b, &pkg); err != nil {
		t.Fatal(err)
	}
	if len(pkg.Items) == 0 {
		t.Fatalf("build_context returned no items: %s", b)
	}
	if len(pkg.Evidence) == 0 {
		t.Fatalf("build_context returned no raw evidence: %s", b)
	}
	if len(pkg.Coverage.Conversations) == 0 || len(pkg.Coverage.TopicIDs) == 0 {
		t.Fatalf("build_context coverage not populated: %+v", pkg.Coverage)
	}
	if !pkg.Degraded || pkg.DegradeReason == "" {
		t.Fatalf("build_context without decision engine = degraded %v reason %q", pkg.Degraded, pkg.DegradeReason)
	}
	if pkg.Trace.DecisionRerank {
		t.Fatal("build_context reported a decision rerank without an engine")
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "build_context", Arguments: map[string]any{
		"query": "设备的固件升级情况", "mode": "lexical", "retrieval_version": "v2", "include_raw_evidence": true,
	}})
	if err != nil || res.IsError {
		t.Fatalf("v2 MCP: %v %+v", err, res)
	}
	b, _ = json.Marshal(res.StructuredContent)
	var v2 struct {
		Items       []memory.Item   `json:"items"`
		Sufficiency json.RawMessage `json:"sufficiency"`
	}
	if err := json.Unmarshal(b, &v2); err != nil {
		t.Fatal(err)
	}
	if len(v2.Items) == 0 || len(v2.Sufficiency) == 0 {
		t.Fatalf("v2 fields/recall missing: %s", b)
	}
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	foundFusion := false
	for _, tool := range tools.Tools {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(schema, &decoded); err != nil {
			t.Fatal(err)
		}
		if tool.Name == "build_context" {
			foundFusion = len(decoded.Properties["fusion"]) > 0
		}
		if tool.Name == "get_current_context" && len(decoded.Properties["fusion"]) > 0 {
			t.Fatal("projection exposed fusion")
		}
	}
	if !foundFusion {
		t.Fatal("build_context schema omits fusion")
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "build_context", Arguments: map[string]any{
		"query": "同步", "mode": "lexical", "retrieval_version": "v2", "fusion": "rrf",
	}})
	if err != nil || res.IsError {
		t.Fatalf("rrf MCP: %v %+v", err, res)
	}
	b, _ = json.Marshal(res.StructuredContent)
	var experiment contextbuild.Package
	if err := json.Unmarshal(b, &experiment); err != nil {
		t.Fatal(err)
	}
	if experiment.Trace.Fusion != "rrf" || len(experiment.Ranking) == 0 || experiment.Ranking[0].Ranks[contextbuild.SourceLexical] <= 0 {
		t.Fatalf("rrf MCP output: %s", b)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "build_context", Arguments: map[string]any{
		"query": "同步", "retrieval_version": "v2", "fusion": "rrf", "topic_ids": []string{"topic:sync"},
	}})
	if err != nil || !res.IsError {
		t.Fatalf("topic-scoped rrf accepted: %v %+v", err, res)
	}

}

// TestSpeakerBindingToolsOverMCP exercises the speaker identity contract over
// the MCP surface: propose a label, confirm it for one transcript revision,
// observe the revision-scoped projection, list the row, then reject and revoke,
// plus the validation errors for unknown actions and missing required fields.
func TestSpeakerBindingToolsOverMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "speakers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec(`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json)
		VALUES('conv:spk','title','','v1','','rec:spk','sha','v1',1000,'{}','{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,recording_started_at,absolute_time_known)
		VALUES('rec:spk','conv:spk','file','sha',1000,NULL,0)`); err != nil {
		t.Fatal(err)
	}
	// Evidence turns the proposals cite: two turns for speaker_0 and one for
	// speaker_1, all part of the recording's active rev-1 attachment.
	if _, err := store.DB().Exec(`INSERT INTO source_attachments(id, conversation_id, recording_id, segment_index, segment_id, transcript_revision, source_json, result_json, content_sha256, active)
		VALUES('att:spk','conv:spk','rec:spk',0,'seg-a','rev-1','{}','{}','sha',1)`); err != nil {
		t.Fatal(err)
	}
	for _, turn := range []struct{ id, label, original string }{
		{"turn-1", "speaker_0", "seg-a/rev-1/t-1"},
		{"turn-2", "speaker_0", "seg-a/rev-1/t-2"},
		{"turn-3", "speaker_1", "seg-a/rev-1/t-3"},
	} {
		if _, err := store.DB().Exec(`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json)
			VALUES(?, 'conv:spk', 'rec:spk', 0, 1000, 2000, ?, NULL, '原话内容', 'sha', 'v1', ?, '{}')`, turn.id, turn.label, turn.original); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec(`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:spk', ?)`, turn.id); err != nil {
			t.Fatal(err)
		}
	}

	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(store, app.New(store, nil, nil, ""), nil, false).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	call := func(t *testing.T, name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	decode := func(t *testing.T, res *mcp.CallToolResult, out any) {
		t.Helper()
		if res.IsError {
			t.Fatalf("tool rejected valid input: %+v", res.Content)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	projection := func(t *testing.T, recordingID, revision string) map[string]string {
		t.Helper()
		var out SpeakerProjectionResult
		decode(t, call(t, "get_speaker_projection", map[string]any{"recording_id": recordingID, "transcript_revision": revision}), &out)
		if out.Projection == nil {
			t.Fatal("projection is null, want an empty map")
		}
		if !out.Experimental || out.RecordingID != recordingID || out.TranscriptRevision != revision {
			t.Fatalf("projection envelope = %+v", out)
		}
		return out.Projection
	}

	// Propose: a proposal is not an accepted identity yet, so the projection
	// stays empty.
	var proposed memory.SpeakerBinding
	decode(t, call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:spk", "speaker_scoped_id": "speaker_0",
		"transcript_revision": "rev-1", "evidence_turn_ids": []string{"turn-1", "turn-2"}, "model": "curator",
	}), &proposed)
	if proposed.Status != "proposed" || proposed.Version != 1 || proposed.PersonID != "" {
		t.Fatalf("proposal = %+v", proposed)
	}
	if proposed.RecordingID != "rec:spk" || proposed.SpeakerScopedID != "speaker_0" || proposed.TranscriptRevision != "rev-1" {
		t.Fatalf("proposal scoping = %+v", proposed)
	}
	if len(proposed.EvidenceTurnIDs) != 2 || proposed.EvidenceTurnIDs[0] != "turn-1" {
		t.Fatalf("proposal evidence = %+v", proposed.EvidenceTurnIDs)
	}
	if got := projection(t, "rec:spk", "rev-1"); len(got) != 0 {
		t.Fatalf("proposed binding leaked into projection: %v", got)
	}

	// Confirm with a case-insensitive action resolves the label for rev-1 only.
	var confirmed memory.SpeakerBinding
	decode(t, call(t, "review_speaker_binding", map[string]any{
		"binding_id": proposed.ID, "action": "Confirm", "person_id": "person:alice", "reviewer": "reviewer-a",
	}), &confirmed)
	if confirmed.Status != "confirmed" || confirmed.PersonID != "person:alice" || confirmed.ID != proposed.ID {
		t.Fatalf("confirmation = %+v", confirmed)
	}
	if got := projection(t, "rec:spk", "rev-1"); len(got) != 1 || got["speaker_0"] != "person:alice" {
		t.Fatalf("rev-1 projection = %v, want speaker_0 -> person:alice", got)
	}
	if other := projection(t, "rec:spk", "rev-2"); len(other) != 0 {
		t.Fatalf("identity leaked into another revision: %v", other)
	}

	// list_speaker_bindings returns the row under an experimental envelope.
	var list SpeakerBindingList
	decode(t, call(t, "list_speaker_bindings", map[string]any{"recording_id": "rec:spk"}), &list)
	if !list.Experimental || len(list.Bindings) != 1 || list.Bindings[0].ID != proposed.ID || list.Bindings[0].Status != "confirmed" {
		t.Fatalf("binding list = %+v", list)
	}
	var narrowed SpeakerBindingList
	decode(t, call(t, "list_speaker_bindings", map[string]any{"recording_id": "rec:spk", "speaker_scoped_id": "speaker_0"}), &narrowed)
	if len(narrowed.Bindings) != 1 {
		t.Fatalf("narrowed list = %+v", narrowed.Bindings)
	}
	var none SpeakerBindingList
	decode(t, call(t, "list_speaker_bindings", map[string]any{"recording_id": "rec:spk", "speaker_scoped_id": "speaker_9"}), &none)
	if none.Bindings == nil || len(none.Bindings) != 0 {
		t.Fatalf("unknown label list = %+v, want empty non-nil", none.Bindings)
	}

	// Reject a second label: the verdict is recorded, the projection unchanged.
	var second memory.SpeakerBinding
	decode(t, call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:spk", "speaker_scoped_id": "speaker_1", "transcript_revision": "rev-1",
		"evidence_turn_ids": []string{"turn-3"},
	}), &second)
	if len(second.EvidenceTurnIDs) != 1 || second.EvidenceTurnIDs[0] != "turn-3" {
		t.Fatalf("proposal evidence = %+v, want [turn-3]", second.EvidenceTurnIDs)
	}
	var rejected memory.SpeakerBinding
	decode(t, call(t, "review_speaker_binding", map[string]any{
		"binding_id": second.ID, "action": "reject", "reviewer": "reviewer-b", "note": "not the same speaker",
	}), &rejected)
	if rejected.Status != "rejected" || rejected.ID != second.ID {
		t.Fatalf("rejection = %+v", rejected)
	}
	if got := projection(t, "rec:spk", "rev-1"); len(got) != 1 || got["speaker_0"] != "person:alice" {
		t.Fatalf("reject disturbed projection: %v", got)
	}

	// Revoke the confirmed identity: it disappears from the projection while the
	// row keeps its audit history.
	var revoked memory.SpeakerBinding
	decode(t, call(t, "review_speaker_binding", map[string]any{
		"binding_id": proposed.ID, "action": "revoke", "reviewer": "reviewer-a", "note": "misidentified",
	}), &revoked)
	if revoked.Status != "revoked" || revoked.ID != proposed.ID {
		t.Fatalf("revocation = %+v", revoked)
	}
	if got := projection(t, "rec:spk", "rev-1"); len(got) != 0 {
		t.Fatalf("revoked binding still resolves: %v", got)
	}
	decode(t, call(t, "list_speaker_bindings", map[string]any{"recording_id": "rec:spk"}), &list)
	if len(list.Bindings) != 2 {
		t.Fatalf("history after revoke = %+v, want both rows", list.Bindings)
	}

	// Unknown actions and missing required fields are refused with errors.
	for _, bad := range []struct {
		name string
		args map[string]any
	}{
		{"review_speaker_binding", map[string]any{"binding_id": proposed.ID, "action": "merge", "reviewer": "r"}},
		{"review_speaker_binding", map[string]any{"action": "confirm", "person_id": "person:x", "reviewer": "r"}},
		{"review_speaker_binding", map[string]any{"binding_id": proposed.ID, "action": "confirm", "reviewer": "r"}},
		{"review_speaker_binding", map[string]any{"binding_id": proposed.ID, "action": "confirm", "person_id": "person:x"}},
		{"propose_speaker_binding", map[string]any{"speaker_scoped_id": "speaker_0", "transcript_revision": "rev-1"}},
		{"propose_speaker_binding", map[string]any{"recording_id": "rec:spk", "transcript_revision": "rev-1"}},
		{"propose_speaker_binding", map[string]any{"recording_id": "rec:spk", "speaker_scoped_id": "speaker_0"}},
		// Complete required fields but no cited evidence: proposals must carry
		// revision-scoped evidence, otherwise nothing anchors the claim.
		{"propose_speaker_binding", map[string]any{"recording_id": "rec:spk", "speaker_scoped_id": "speaker_0", "transcript_revision": "rev-1"}},
		{"get_speaker_projection", map[string]any{"transcript_revision": "rev-1"}},
		{"get_speaker_projection", map[string]any{"recording_id": "rec:spk"}},
		{"list_speaker_bindings", map[string]any{}},
	} {
		if res := call(t, bad.name, bad.args); !res.IsError {
			t.Fatalf("%s accepted invalid input %v", bad.name, bad.args)
		}
	}
}

// TestSpeakerBindingEvidenceRulesOverMCP proves over the real MCP surface that
// propose_speaker_binding and review_speaker_binding enforce the same evidence
// rules the HTTP service already applies: a proposal needs non-empty evidence
// from the recording's active transcript revision, evidence from another
// recording or a superseded revision is refused, a binding whose evidence was
// superseded can no longer be reviewed, and legal evidence keeps the whole
// propose/confirm flow working. Failed proposals must not write rows.
func TestSpeakerBindingEvidenceRulesOverMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := memory.Open(filepath.Join(t.TempDir(), "speaker-evidence.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	seed := []string{
		`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json) VALUES('conv:ev-a','A','','v1','','rec:ev-a','sha','v1',1000,'{}','{}')`,
		`INSERT INTO conversations(id,title,summary,annotation_version,annotation_basis,recording_id,source_sha256,transcript_version,duration_ms,transcript_json,annotations_json) VALUES('conv:ev-b','B','','v1','','rec:ev-b','sha','v1',1000,'{}','{}')`,
		`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,recording_started_at,absolute_time_known) VALUES('rec:ev-a','conv:ev-a','file','sha',1000,NULL,0)`,
		`INSERT INTO recordings(id,conversation_id,source_file,source_sha256,duration_ms,recording_started_at,absolute_time_known) VALUES('rec:ev-b','conv:ev-b','file','sha',1000,NULL,0)`,
		// rec:ev-a: active rev-1 attachment plus a superseded rev-0 one.
		`INSERT INTO source_attachments(id, conversation_id, recording_id, segment_index, segment_id, transcript_revision, source_json, result_json, content_sha256, active) VALUES('att:ev-a1','conv:ev-a','rec:ev-a',0,'seg-a','rev-1','{}','{}','sha',1)`,
		`INSERT INTO source_attachments(id, conversation_id, recording_id, segment_index, segment_id, transcript_revision, source_json, result_json, content_sha256, active) VALUES('att:ev-a0','conv:ev-a','rec:ev-a',1,'seg-old','rev-0','{}','{}','sha',0)`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn-a1','conv:ev-a','rec:ev-a',0,1000,2000,'speaker_0',NULL,'第一条原话','sha','v1','seg-a/rev-1/t-1','{}')`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn-a2','conv:ev-a','rec:ev-a',0,2000,3000,'speaker_0',NULL,'第二条原话','sha','v1','seg-a/rev-1/t-2','{}')`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn-a3','conv:ev-a','rec:ev-a',0,3000,4000,'speaker_1',NULL,'第三条原话','sha','v1','seg-a/rev-1/t-3','{}')`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn-old','conv:ev-a','rec:ev-a',1,4000,5000,'speaker_1',NULL,'旧修订原话','sha','v1','seg-old/rev-0/t-1','{}')`,
		`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:ev-a1','turn-a1')`,
		`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:ev-a1','turn-a2')`,
		`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:ev-a1','turn-a3')`,
		`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:ev-a0','turn-old')`,
		// rec:ev-b: its own active revision with a differently labeled turn.
		`INSERT INTO source_attachments(id, conversation_id, recording_id, segment_index, segment_id, transcript_revision, source_json, result_json, content_sha256, active) VALUES('att:ev-b1','conv:ev-b','rec:ev-b',0,'seg-b','rev-1','{}','{}','sha',1)`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn-b1','conv:ev-b','rec:ev-b',0,1000,2000,'speaker_0',NULL,'另一录音原话','sha','v1','seg-b/rev-1/t-1','{}')`,
		`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:ev-b1','turn-b1')`,
	}
	for _, stmt := range seed {
		if _, err := store.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(store, app.New(store, nil, nil, ""), nil, false).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	call := func(t *testing.T, name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	decode := func(t *testing.T, res *mcp.CallToolResult, out any) {
		t.Helper()
		if res.IsError {
			t.Fatalf("tool rejected valid input: %+v", res.Content)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	bindingCount := func(t *testing.T, recordingID string) int {
		t.Helper()
		var list SpeakerBindingList
		decode(t, call(t, "list_speaker_bindings", map[string]any{"recording_id": recordingID}), &list)
		return len(list.Bindings)
	}

	// No evidence: a proposal that cites no turns is refused and writes nothing.
	if res := call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:ev-a", "speaker_scoped_id": "speaker_0", "transcript_revision": "rev-1",
	}); !res.IsError {
		t.Fatal("propose_speaker_binding accepted a proposal without evidence")
	}
	// Cross-recording evidence: the turn exists, but in another recording.
	if res := call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:ev-a", "speaker_scoped_id": "speaker_0", "transcript_revision": "rev-1",
		"evidence_turn_ids": []string{"turn-b1"},
	}); !res.IsError {
		t.Fatal("propose_speaker_binding accepted evidence from another recording")
	}
	// Superseded evidence: the cited turn only belongs to an inactive revision.
	if res := call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:ev-a", "speaker_scoped_id": "speaker_1", "transcript_revision": "rev-1",
		"evidence_turn_ids": []string{"turn-old"},
	}); !res.IsError {
		t.Fatal("propose_speaker_binding accepted superseded-revision evidence")
	}
	// Evidence cited for the wrong label does not anchor the claim either.
	if res := call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:ev-a", "speaker_scoped_id": "speaker_1", "transcript_revision": "rev-1",
		"evidence_turn_ids": []string{"turn-a1"},
	}); !res.IsError {
		t.Fatal("propose_speaker_binding accepted another label's evidence")
	}
	if got := bindingCount(t, "rec:ev-a"); got != 0 {
		t.Fatalf("rejected proposals wrote %d rows, want 0", got)
	}

	// Legal evidence: the happy path still works end to end.
	var proposed memory.SpeakerBinding
	decode(t, call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:ev-a", "speaker_scoped_id": "speaker_0", "transcript_revision": "rev-1",
		"evidence_turn_ids": []string{"turn-a1", "turn-a2"},
	}), &proposed)
	if proposed.Status != "proposed" || proposed.TranscriptRevision != "rev-1" || len(proposed.EvidenceTurnIDs) != 2 {
		t.Fatalf("proposal = %+v", proposed)
	}
	var confirmed memory.SpeakerBinding
	decode(t, call(t, "review_speaker_binding", map[string]any{
		"binding_id": proposed.ID, "action": "confirm", "person_id": "person:alice", "reviewer": "reviewer-a",
	}), &confirmed)
	if confirmed.Status != "confirmed" || confirmed.PersonID != "person:alice" {
		t.Fatalf("confirmation = %+v", confirmed)
	}
	// A second label is proposed and rejected with its own valid evidence.
	var second memory.SpeakerBinding
	decode(t, call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:ev-a", "speaker_scoped_id": "speaker_1", "transcript_revision": "rev-1",
		"evidence_turn_ids": []string{"turn-a3"},
	}), &second)
	var rejected memory.SpeakerBinding
	decode(t, call(t, "review_speaker_binding", map[string]any{
		"binding_id": second.ID, "action": "reject", "reviewer": "reviewer-b", "note": "wrong speaker",
	}), &rejected)
	if rejected.Status != "rejected" {
		t.Fatalf("rejection = %+v", rejected)
	}
	var projection SpeakerProjectionResult
	decode(t, call(t, "get_speaker_projection", map[string]any{"recording_id": "rec:ev-a", "transcript_revision": "rev-1"}), &projection)
	if len(projection.Projection) != 1 || projection.Projection["speaker_0"] != "person:alice" {
		t.Fatalf("rev-1 projection = %+v", projection.Projection)
	}

	// Supersede rev-1 with a corrected rev-2 attachment carrying fresh turns:
	// the stored bindings now cite stale evidence, so every review action on
	// them is refused and stale evidence can no longer be proposed either.
	supersede := []string{
		`UPDATE source_attachments SET active=0 WHERE id='att:ev-a1'`,
		`INSERT INTO source_attachments(id, conversation_id, recording_id, segment_index, segment_id, transcript_revision, source_json, result_json, content_sha256, active) VALUES('att:ev-a2','conv:ev-a','rec:ev-a',0,'seg-a','rev-2','{}','{}','sha2',1)`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn-a1r2','conv:ev-a','rec:ev-a',0,1000,2000,'speaker_0',NULL,'修订后第一条','sha','v2','seg-a/rev-2/t-1','{}')`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn-a2r2','conv:ev-a','rec:ev-a',0,2000,3000,'speaker_0',NULL,'修订后第二条','sha','v2','seg-a/rev-2/t-2','{}')`,
		`INSERT INTO turns(id,conversation_id,recording_id,segment_index,global_start_ms,global_end_ms,speaker_scoped_id,speaker_entity_id,content,source_sha256,transcript_version,original_turn_id,turn_json) VALUES('turn-a3r2','conv:ev-a','rec:ev-a',0,3000,4000,'speaker_1',NULL,'修订后第三条','sha','v2','seg-a/rev-2/t-3','{}')`,
		`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:ev-a2','turn-a1r2')`,
		`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:ev-a2','turn-a2r2')`,
		`INSERT INTO attachment_turns(attachment_id, turn_id) VALUES('att:ev-a2','turn-a3r2')`,
	}
	for _, stmt := range supersede {
		if _, err := store.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []struct{ desc, action string }{
		{"confirm replay", "confirm"},
		{"revoke", "revoke"},
	} {
		args := map[string]any{"binding_id": confirmed.ID, "action": bad.action, "reviewer": "reviewer-a"}
		if bad.action == "confirm" {
			args["person_id"] = "person:alice"
		}
		if res := call(t, "review_speaker_binding", args); !res.IsError {
			t.Fatalf("review_speaker_binding accepted a stale binding for %s", bad.desc)
		}
	}
	if res := call(t, "review_speaker_binding", map[string]any{
		"binding_id": second.ID, "action": "reject", "reviewer": "reviewer-b",
	}); !res.IsError {
		t.Fatal("review_speaker_binding accepted a stale binding for reject replay")
	}
	if res := call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:ev-a", "speaker_scoped_id": "speaker_0", "transcript_revision": "rev-2",
		"evidence_turn_ids": []string{"turn-a1"},
	}); !res.IsError {
		t.Fatal("propose_speaker_binding accepted superseded-revision evidence after the rerun")
	}
	if got := bindingCount(t, "rec:ev-a"); got != 2 {
		t.Fatalf("bindings after stale reviews = %d, want the 2 legal rows", got)
	}

	// Fresh-revision evidence re-enables the flow: the stale confirmed row is
	// immutable history, so the new claim is the next versioned row for rev-2
	// and confirms cleanly.
	var refreshed memory.SpeakerBinding
	decode(t, call(t, "propose_speaker_binding", map[string]any{
		"recording_id": "rec:ev-a", "speaker_scoped_id": "speaker_0", "transcript_revision": "rev-2",
		"evidence_turn_ids": []string{"turn-a1r2", "turn-a2r2"},
	}), &refreshed)
	if refreshed.ID == proposed.ID || refreshed.Version != proposed.Version+1 || refreshed.TranscriptRevision != "rev-2" || refreshed.Status != "proposed" {
		t.Fatalf("re-proposal = %+v, want a new versioned claim for rev-2 after version %d", refreshed, proposed.Version)
	}
	var reconfirmed memory.SpeakerBinding
	decode(t, call(t, "review_speaker_binding", map[string]any{
		"binding_id": refreshed.ID, "action": "confirm", "person_id": "person:alice", "reviewer": "reviewer-a",
	}), &reconfirmed)
	if reconfirmed.Status != "confirmed" {
		t.Fatalf("re-confirmation = %+v", reconfirmed)
	}
	decode(t, call(t, "get_speaker_projection", map[string]any{"recording_id": "rec:ev-a", "transcript_revision": "rev-2"}), &projection)
	if len(projection.Projection) != 1 || projection.Projection["speaker_0"] != "person:alice" {
		t.Fatalf("rev-2 projection = %+v", projection.Projection)
	}
	// The other recording is unaffected by all of this.
	if got := bindingCount(t, "rec:ev-b"); got != 0 {
		t.Fatalf("rec:ev-b bindings = %d, want 0", got)
	}
}
