package plane

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLegacyPlaneMergesOnceAndRejectsConflicts(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "merge", true: "conflict"}[conflict], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "memory.db")
			ctx := t.Context()
			source, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			e := Event{ID: "old", Type: "fact.observed", Timestamp: at, ObservedAt: at, Source: "test", Content: "legacy", Confidence: 1}
			if _, err := source.Ingest(ctx, []Event{e}); err != nil {
				t.Fatal(err)
			}
			side, err := Open(path + ".events.db")
			if err != nil {
				t.Fatal(err)
			}
			other := e
			other.ID = "web"
			other.Content = "sidecar"
			if conflict {
				other.ID = e.ID
			}
			if _, err := side.Ingest(ctx, []Event{other}); err != nil {
				t.Fatal(err)
			}
			side.Close()
			merged, err := OpenLegacy(ctx, path, nil)
			if conflict {
				if err == nil {
					merged.Close()
					t.Fatal("conflicting event accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			events, err := merged.Search(ctx, Query{})
			if err != nil || len(events) != 2 {
				t.Fatalf("events=%v err=%v", events, err)
			}
			merged.Close()
			// A pre-cutover binary must not make old data reappear after a completed
			// migration. All current processes use the sidecar after cutover.
			e.ID = "late-legacy"
			if _, err := source.Ingest(ctx, []Event{e}); err != nil {
				t.Fatal(err)
			}
			merged, err = OpenLegacy(ctx, path, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer merged.Close()
			events, err = merged.Search(ctx, Query{})
			if err != nil || len(events) != 2 {
				t.Fatalf("repeated migration events=%v err=%v", events, err)
			}
		})
	}
}
