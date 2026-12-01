package mcpserver_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"recordingmcp/internal/app"
	"recordingmcp/internal/mcpserver"
	"recordingmcp/internal/plane"
)

func TestScopedEventTools(t *testing.T) {
	ctx := context.Background()
	service, err := plane.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	newEvent := func(id, typ string, minute int, data map[string]any) plane.Event {
		ts := at.Add(time.Duration(minute) * time.Minute)
		return plane.Event{ID: id, Type: typ, Timestamp: ts, ObservedAt: ts, Source: "test", Content: id, Actors: []string{"person"}, ConversationID: "shared", StructuredData: data}
	}
	seed := []plane.Event{
		newEvent("foreign", "commitment.created", 3, map[string]any{"scope": "b", "commitment_id": "shared"}),
		newEvent("foreign-only", "commitment.created", 0, map[string]any{"scope": "b", "commitment_id": "other"}),
		newEvent("legacy", "topic.fact", 0, nil),
	}
	if _, err := service.Ingest(ctx, seed); err != nil {
		t.Fatal(err)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	mcpserver.RegisterScoped(server, service, func() time.Time { return at.Add(time.Hour) }, false, "a")
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	call := func(name string, args any) *mcp.CallToolResult {
		t.Helper()
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r
	}
	ingest := func(es ...plane.Event) *mcp.CallToolResult {
		return call("ingest_events", mcpserver.IngestInput{Events: es})
	}
	feedback := func(e plane.Event) *mcp.CallToolResult {
		return call("record_feedback", mcpserver.FeedbackInput{Event: e})
	}
	created := newEvent("created", "commitment.created", 1, map[string]any{"commitment_id": "shared"})
	completed := newEvent("completed", "commitment.completed", 2, map[string]any{"target_id": "shared"})
	decodeResult[mcpserver.IngestResult](t, ingest(created))
	decodeResult[mcpserver.FeedbackResult](t, feedback(completed))
	created.StructuredData["scope"] = "a"
	if replay := decodeResult[mcpserver.IngestResult](t, ingest(created)); replay.Inserted != 0 {
		t.Fatalf("explicit scope replay: %+v", replay)
	}
	if !feedback(newEvent("bad-target", "commitment.completed", 4, map[string]any{"target_id": "other"})).IsError {
		t.Fatal("feedback accepted a target from another scope")
	}
	for _, wrong := range []any{"b", "", nil, 3} {
		bad := newEvent("bad", "agent.action.task_created", 4, map[string]any{"scope": wrong})
		if !ingest(newEvent("partial", "topic.fact", 4, nil), bad).IsError || !feedback(bad).IsError {
			t.Fatalf("accepted explicit scope %#v", wrong)
		}
	}
	history, err := (&app.TimeService{Events: service}).History(ctx, "a")
	if err != nil || len(history) != 2 || history[0].ID != created.ID || history[1].ID != completed.ID {
		t.Fatalf("profile history: %+v, %v", history, err)
	}
	for name, args := range map[string]any{
		"search_events":      mcpserver.SearchInput{},
		"get_timeline":       mcpserver.TimelineInput{StartTime: at.Format(time.RFC3339), EndTime: at.Add(time.Hour).Format(time.RFC3339)},
		"get_person_context": mcpserver.PersonInput{PersonID: "person"},
	} {
		r := decodeResult[mcpserver.EventsResult](t, call(name, args))
		if r.Total != 2 || len(r.Events) != 2 || r.Events[0].ID != created.ID || r.Events[1].ID != completed.ID {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	ids := []string{created.ID, completed.ID}
	conv := decodeResult[mcpserver.ConversationResult](t, call("get_conversation_events", mcpserver.ConversationInput{ConversationID: "shared", DetailLevel: "full"}))
	if !reflect.DeepEqual(conv.EventIDs, ids) || len(conv.Events) != 2 || conv.Summary != "created\ncompleted" {
		t.Fatalf("conversation: %+v", conv)
	}
	for _, name := range []string{"get_current_state", "get_commitments"} {
		r := decodeResult[mcpserver.StatesResult](t, call(name, map[string]any{}))
		if len(r.States) != 1 || r.States[0].Status != "completed" || !reflect.DeepEqual(r.States[0].Provenance, ids) {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}
