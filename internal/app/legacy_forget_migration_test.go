package app

import (
	"path/filepath"
	"testing"
	"time"

	"recordingmcp/internal/memory"
	"recordingmcp/internal/plane"
)

func TestLegacyPlaneCutoverHonorsExistingForget(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	path := filepath.Join(filepath.Dir(f.audioDir), "memory.db")
	legacy, err := plane.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	at := time.Now().UTC()
	event := plane.Event{ID: "legacy-forgotten", Type: "fact.observed", Timestamp: at, ObservedAt: at, Source: "test", Content: "private legacy transcript copy", ConversationID: f.conversationID, Confidence: 1}
	if _, err := legacy.Ingest(ctx, []plane.Event{event}); err != nil {
		t.Fatal(err)
	}
	req := memory.ForgetRequest{Scope: "conversation", ConversationID: f.conversationID}
	preview, err := f.svc.PreviewForget(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CommitForget(ctx, preview.Request); err != nil {
		t.Fatal(err)
	}
	current, err := plane.OpenLegacy(ctx, path, f.svc.RetainedLegacyEvents)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	events, err := current.Search(ctx, plane.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.ID == event.ID && e.Content != "" {
			t.Fatalf("cutover resurrected forgotten payload: %+v", e)
		}
	}
}

func TestLegacyPlaneCutoverPreservesIndependentSources(t *testing.T) {
	for _, operation := range []string{"turn-forget", "note-suppression"} {
		t.Run(operation, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			path := filepath.Join(filepath.Dir(f.audioDir), "memory.db")
			legacy, err := plane.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer legacy.Close()
			removed := f.turnRowID(t, "seg-a", "t-1")
			retained := f.turnRowID(t, "seg-b", "t-3")
			var noteID string
			if err := f.store.DB().QueryRow(`SELECT id FROM notes ORDER BY id LIMIT 1`).Scan(&noteID); err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			makeEvent := func(id string, data map[string]any) plane.Event {
				return plane.Event{ID: id, Type: "fact.observed", Timestamp: at, ObservedAt: at, Source: "test", Content: id, Confidence: 1, ConversationID: f.conversationID, StructuredData: data}
			}
			unsafe := makeEvent("removed", map[string]any{"references": []string{removed + "@rev-1"}, "source_note_ids": []string{noteID}})
			mixed := makeEvent("mixed", map[string]any{"references": []string{removed + "@rev-1", retained + "@rev-1"}, "source_note_ids": []string{noteID}})
			mixed.ConversationID = ""
			dependent := makeEvent("dependent", map[string]any{"target_event_id": "removed"})
			dependent.ConversationID = ""
			independent := makeEvent("independent", map[string]any{"references": []string{retained + "@rev-1"}})
			for _, event := range []plane.Event{unsafe, mixed, dependent, independent} {
				if _, err := legacy.Ingest(ctx, []plane.Event{event}); err != nil {
					t.Fatal(err)
				}
			}
			if operation == "turn-forget" {
				req := memory.ForgetRequest{Scope: "turn", TurnID: removed, AllowWholeAudioRemoval: true}
				preview, err := f.svc.PreviewForget(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.svc.CommitForget(ctx, preview.Request); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := f.svc.SuppressNote(ctx, f.conversationID, noteID, "v1"); err != nil {
					t.Fatal(err)
				}
			}
			current, err := plane.OpenLegacy(ctx, path, f.svc.RetainedLegacyEvents)
			if err != nil {
				t.Fatal(err)
			}
			defer current.Close()
			events, err := current.Search(ctx, plane.Query{})
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].ID != "independent" {
				t.Fatalf("retained events=%+v", events)
			}
		})
	}
}
