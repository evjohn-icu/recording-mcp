package semantic

import (
	"context"
	"testing"
)

func TestReadyAndPruneIgnoreSupersededSources(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	seedConversation(t, db, "c", "r")
	seedTurn(t, db, "old", "c", "r", "synthetic source")
	p := NewHashProvider(64)
	ix := &Indexer{DB: db, Provider: p}
	if _, err := ix.IndexAll(ctx); err != nil {
		t.Fatal(err)
	}
	markTurnStale(t, db, "old", "c", "r")
	exact := &SQLiteRetriever{DB: db, Provider: p}
	if ready, err := exact.Ready(ctx); err != nil || ready {
		t.Fatalf("old source readiness=%v err=%v", ready, err)
	}
	n, err := ix.Prune(ctx)
	if err != nil || n != 1 {
		t.Fatalf("pruned=%d err=%v", n, err)
	}
	seedTurn(t, db, "new", "c", "r", "synthetic source")
	if _, err := ix.IndexAll(ctx); err != nil {
		t.Fatal(err)
	}
	if ready, err := exact.Ready(ctx); err != nil || !ready {
		t.Fatalf("current source readiness=%v err=%v", ready, err)
	}
	hits, err := exact.Search(ctx, "synthetic source", SearchOptions{})
	if err != nil || len(hits) != 1 || hits[0].ArtifactID != "new" {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
}
