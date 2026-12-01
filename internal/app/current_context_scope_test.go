package app

import (
	"context"
	"slices"
	"testing"

	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/projection"
)

func TestCurrentContextMultipleConversationScope(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	addConversation := func(name, text string) string {
		t.Helper()
		segment := sampleSegment(name, 0, nil, []asrinput.Turn{turnWithTimes("t", 1, text, 0, 0, 1000)})
		segment.Source.ConversationID = name
		segment.Source.RecordingID = name
		report, err := f.store.IngestTranscript(ctx, segment)
		if err != nil {
			t.Fatal(err)
		}
		err = f.store.ApplyAnnotations(ctx, report.ConversationID, "", memory.Annotations{
			Version: 1, ConversationID: report.ConversationID, RecordingID: report.RecordingID,
			Title: name, AnnotationVersion: "v1", AnnotationBasis: "test", Summary: text,
			Notes: []memory.NoteAnnotation{{ID: "note:scope", Kind: "intention", Summary: text, EvidenceTurnIDs: []string{originalTurnID(name, "t")}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return report.ConversationID
	}
	inside := addConversation("inside", "quartzite")
	addConversation("outside", "quartzite obsidian")
	req := projection.Request{ConversationIDs: []string{inside, f.conversationID}, Kinds: []projection.Kind{projection.KindCommitment}}
	for _, tc := range []struct {
		query  string
		want   []string
		noHits bool
	}{
		{"quartzite", []string{inside}, false},
		{"obsidian", []string{inside, f.conversationID}, true},
	} {
		t.Run(tc.query, func(t *testing.T) {
			result, err := f.svc.CurrentContext(ctx, tc.query, req)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, obj := range result.Objects {
				got = append(got, obj.ConversationIDs...)
			}
			slices.Sort(got)
			slices.Sort(tc.want)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("projected conversations = %v, want %v", got, tc.want)
			}
			noHits := slices.ContainsFunc(result.Unresolved, func(u projection.Unresolved) bool { return u.Reason == "no_retrieval_hits" })
			if noHits != tc.noHits {
				t.Fatalf("no_retrieval_hits = %t, want %t", noHits, tc.noHits)
			}
		})
	}
}
