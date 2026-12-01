package memory

// These regressions pin that Query and GetItem never report metadata they
// could not verify: the per-item lookups (staleness, provenance, topics,
// ambient class) run as separate SQL after the main row query, and a failure
// there must fail the read instead of degrading into stale=false, empty
// provenance, an empty topic list or ambient=false.
//
// Each failure is reproduced deterministically by renaming one metadata table
// away: SQL referencing it fails with "no such table" while untouched queries
// keep working, and renaming it back restores the store exactly. This is pure
// test-side fault injection; no production fault hook exists or is added.

import (
	"context"
	"strings"
	"testing"
)

// metadataFixture holds two synthetic conversations: an ingested one whose
// rev-1 turn and note were invalidated by a rev-2 supersede (current rev-2
// turn classified ambient), and a legacy Import one with no attachment or
// derived-artifact rows.
type metadataFixture struct {
	conv          string
	staleTurnID   string
	currentTurnID string
	noteID        string
	legacyConv    string
	legacyTurnID  string
	legacyNoteID  string
}

func seedMetadataFixture(t *testing.T) (*Store, metadataFixture) {
	t.Helper()
	s := openTempStore(t)
	ctx := context.Background()

	v1 := sampleResult("seg-a", "rev-1", 0)
	v1.Turns[0].Text = "audit superseded utterance"
	report, err := s.IngestTranscript(ctx, v1)
	if err != nil {
		t.Fatal(err)
	}
	conv := report.ConversationID
	if err := s.ApplyAnnotations(ctx, conv, "", Annotations{
		ConversationID:    conv,
		Title:             "audit conversation",
		AnnotationVersion: "ann-a1",
		Topics:            []TopicAnnotation{{ID: "topic:audit", Title: "Audit"}},
		Notes: []NoteAnnotation{{
			ID:              "note:audit",
			Kind:            "observation",
			TopicIDs:        []string{"topic:audit"},
			Summary:         "audit note over the first revision",
			EvidenceTurnIDs: []string{"seg-a/rev-1/utt-1"},
		}},
		TurnTopics: []TurnTopicAnnotation{{TurnID: "seg-a/rev-1/utt-1", TopicIDs: []string{"topic:audit"}}},
	}); err != nil {
		t.Fatalf("apply annotations: %v", err)
	}
	v2 := sampleResult("seg-a", "rev-2", 0)
	v2.Turns[0].Text = "audit current utterance"
	v2.Source.SupersedesRevision = "rev-1"
	if _, err := s.IngestTranscript(ctx, v2); err != nil {
		t.Fatalf("supersede rev-1: %v", err)
	}

	fx := metadataFixture{conv: conv, legacyConv: "conv:test"}
	if err := s.db.QueryRow(`SELECT id FROM turns WHERE original_turn_id=?`, "seg-a/rev-1/utt-1").Scan(&fx.staleTurnID); err != nil {
		t.Fatalf("resolve stale turn: %v", err)
	}
	if err := s.db.QueryRow(`SELECT id FROM turns WHERE original_turn_id=?`, "seg-a/rev-2/utt-1").Scan(&fx.currentTurnID); err != nil {
		t.Fatalf("resolve current turn: %v", err)
	}
	fx.noteID = NoteRowID(conv, "note:audit")

	// The content classifier rules do not fire on this text; the model pass
	// records the ambient class explicitly.
	mustExec(t, s, `INSERT INTO turn_classes(turn_id,class,subtype,method,created_at) VALUES(?,?,?,?,?)`,
		fx.currentTurnID, "ambient", "music_lyrics", "model", 0)

	tr, la := synthetic()
	if _, err := s.Import(ctx, tr, la, "synthetic.wav", strings.Repeat("a", 64)); err != nil {
		t.Fatalf("legacy import: %v", err)
	}
	fx.legacyTurnID = turnKey(la.RecordingID, "seg01-turn0001")
	fx.legacyNoteID = NoteRowID(la.ConversationID, "note:one")
	return s, fx
}

// breakTable simulates an unavailable metadata source; restoring the name
// makes the failure disappear again, so the fault lives only inside the test.
func breakTable(t *testing.T, s *Store, table string) {
	t.Helper()
	if _, err := s.db.Exec(`ALTER TABLE ` + table + ` RENAME TO ` + table + `_broken`); err != nil {
		t.Fatalf("break %s: %v", table, err)
	}
}

func restoreTable(t *testing.T, s *Store, table string) {
	t.Helper()
	if _, err := s.db.Exec(`ALTER TABLE ` + table + `_broken RENAME TO ` + table); err != nil {
		t.Fatalf("restore %s: %v", table, err)
	}
}

func pageItems(t *testing.T, page Page) map[string]Item {
	t.Helper()
	out := make(map[string]Item, len(page.Items))
	for _, it := range page.Items {
		if _, dup := out[it.ID]; dup {
			t.Fatalf("duplicate item %s in page: %+v", it.ID, page.Items)
		}
		out[it.ID] = it
	}
	return out
}

// requireAuditBaseline pins the healthy audit page and GetItem metadata the
// fault tests must not lose.
func requireAuditBaseline(t *testing.T, s *Store, fx metadataFixture) {
	t.Helper()
	ctx := context.Background()
	page, err := s.Query(ctx, Query{ConversationID: fx.conv, IncludeTurns: true, IncludeStale: true, IncludeAmbient: true})
	if err != nil {
		t.Fatalf("healthy audit query failed: %v", err)
	}
	items := pageItems(t, page)
	if _, ok := items[fx.conv]; !ok {
		t.Fatalf("audit page lost the conversation item: %+v", page.Items)
	}
	staleTurn, currentTurn, note := items[fx.staleTurnID], items[fx.currentTurnID], items[fx.noteID]
	if !staleTurn.Stale || len(staleTurn.DerivedFrom) != 1 || staleTurn.DerivedFrom[0] != "rev-1" || len(staleTurn.TopicIDs) != 1 || staleTurn.Ambient {
		t.Fatalf("stale turn metadata wrong: %+v", staleTurn)
	}
	if currentTurn.Stale || len(currentTurn.DerivedFrom) != 1 || currentTurn.DerivedFrom[0] != "rev-2" || !currentTurn.Ambient {
		t.Fatalf("current turn metadata wrong: %+v", currentTurn)
	}
	if !note.Stale || len(note.DerivedFrom) != 1 || note.DerivedFrom[0] != "rev-1" || len(note.TopicIDs) != 1 || note.Ambient {
		t.Fatalf("stale note metadata wrong: %+v", note)
	}
	detail, err := s.GetItem(ctx, fx.noteID, true)
	if err != nil {
		t.Fatalf("healthy audit GetItem failed: %v", err)
	}
	if !detail.Item.Stale || len(detail.Item.DerivedFrom) != 1 || detail.Item.DerivedFrom[0] != "rev-1" {
		t.Fatalf("stale note detail wrong: %+v", detail.Item)
	}
}

// requireLegacyBaseline pins that rows without attachment or derived-artifact
// state keep legitimately empty staleness and provenance, with nil error.
func requireLegacyBaseline(t *testing.T, s *Store, fx metadataFixture) {
	t.Helper()
	ctx := context.Background()
	page, err := s.Query(ctx, Query{ConversationID: fx.legacyConv, IncludeTurns: true})
	if err != nil {
		t.Fatalf("healthy legacy query failed: %v", err)
	}
	items := pageItems(t, page)
	note := items[fx.legacyNoteID]
	if len(note.TopicIDs) != 1 || note.TopicIDs[0] != "topic:device" || note.Stale || len(note.DerivedFrom) != 0 {
		t.Fatalf("legacy note metadata wrong: %+v", note)
	}
	turn := items[fx.legacyTurnID]
	if len(turn.TopicIDs) != 1 || turn.TopicIDs[0] != "topic:device" || turn.Stale || len(turn.DerivedFrom) != 0 {
		t.Fatalf("legacy turn metadata wrong: %+v", turn)
	}
	detail, err := s.GetItem(ctx, fx.legacyNoteID, false)
	if err != nil {
		t.Fatalf("healthy legacy GetItem failed: %v", err)
	}
	if len(detail.Item.TopicIDs) != 1 || detail.Item.Stale || len(detail.Item.DerivedFrom) != 0 {
		t.Fatalf("legacy note detail wrong: %+v", detail.Item)
	}
}

// TestDerivedArtifactsUnavailableFailsAuditReads pins that a failed
// derived_artifacts lookup fails the audit read instead of reporting a stale
// note as current; reads that do not consult the table keep working.
func TestDerivedArtifactsUnavailableFailsAuditReads(t *testing.T) {
	s, fx := seedMetadataFixture(t)
	ctx := context.Background()
	requireAuditBaseline(t, s, fx)

	breakTable(t, s, "derived_artifacts")

	detail, err := s.GetItem(ctx, fx.noteID, true)
	if err == nil {
		t.Fatalf("GetItem silently returned the stale note as current: stale=%v derived_from=%v", detail.Item.Stale, detail.Item.DerivedFrom)
	}
	if _, err = s.GetItem(ctx, fx.noteID, false); err == nil {
		t.Fatal("GetItem resolved a note whose staleness predicate could not be evaluated")
	}
	if _, err = s.GetItem(ctx, fx.legacyNoteID, true); err == nil {
		t.Fatal("GetItem resolved a note without being able to verify its staleness")
	}
	if _, err = s.Query(ctx, Query{ConversationID: fx.conv, IncludeTurns: true, IncludeStale: true, IncludeAmbient: true}); err == nil {
		t.Fatal("Query silently returned a page whose note staleness lookup failed")
	}
	turn, err := s.GetItem(ctx, fx.staleTurnID, true)
	if err != nil {
		t.Fatalf("unrelated turn read broke with derived_artifacts: %v", err)
	}
	if !turn.Item.Stale {
		t.Fatalf("stale turn lost its marker: %+v", turn.Item)
	}

	restoreTable(t, s, "derived_artifacts")
	requireAuditBaseline(t, s, fx)
}

// TestSourceAttachmentsUnavailableFailsStaleAndProvenanceReads pins that the
// attachment-backed staleness and provenance lookups surface their SQL errors
// instead of reporting stale=false with empty provenance.
func TestSourceAttachmentsUnavailableFailsStaleAndProvenanceReads(t *testing.T) {
	s, fx := seedMetadataFixture(t)
	ctx := context.Background()
	requireAuditBaseline(t, s, fx)
	requireLegacyBaseline(t, s, fx)

	breakTable(t, s, "source_attachments")

	if _, err := s.Query(ctx, Query{ConversationID: fx.conv, IncludeTurns: true, IncludeStale: true, IncludeAmbient: true}); err == nil {
		t.Fatal("Query silently returned a page with failing staleness/provenance lookups")
	}
	if _, err := s.Query(ctx, Query{ConversationID: fx.legacyConv, IncludeTurns: true}); err == nil {
		t.Fatal("Query silently served legacy rows while their staleness lookup failed")
	}
	for _, id := range []string{fx.staleTurnID, fx.currentTurnID, fx.legacyTurnID, fx.noteID} {
		if _, err := s.GetItem(ctx, id, true); err == nil {
			t.Fatalf("GetItem silently served %s while its attachment metadata lookup failed", id)
		}
	}

	restoreTable(t, s, "source_attachments")
	requireAuditBaseline(t, s, fx)
}

// TestTurnTopicsUnavailableFailsTopicMetadataReads pins that a failed
// turn_topics lookup fails Query and GetItem instead of silently emptying the
// turns' topic lists; notes carry their topics inline and keep working.
func TestTurnTopicsUnavailableFailsTopicMetadataReads(t *testing.T) {
	s, fx := seedMetadataFixture(t)
	ctx := context.Background()
	requireLegacyBaseline(t, s, fx)

	breakTable(t, s, "turn_topics")

	if _, err := s.Query(ctx, Query{ConversationID: fx.legacyConv, IncludeTurns: true}); err == nil {
		t.Fatal("Query silently returned turns with a failed topic lookup")
	}
	if _, err := s.GetItem(ctx, fx.legacyTurnID, false); err == nil {
		t.Fatal("GetItem silently returned a turn with a failed topic lookup")
	}
	if _, err := s.GetItem(ctx, fx.legacyNoteID, false); err != nil {
		t.Fatalf("unrelated note read broke with turn_topics: %v", err)
	}

	restoreTable(t, s, "turn_topics")
	requireLegacyBaseline(t, s, fx)
}

// TestAmbientLookupFailureFailsAmbientQueries pins that, with IncludeAmbient
// requested, a failed ambient lookup fails the Query instead of silently
// reporting ambient=false.
func TestAmbientLookupFailureFailsAmbientQueries(t *testing.T) {
	s, fx := seedMetadataFixture(t)
	ctx := context.Background()
	requireAuditBaseline(t, s, fx)

	breakTable(t, s, "turn_classes")

	if _, err := s.Query(ctx, Query{ConversationID: fx.conv, IncludeTurns: true, IncludeStale: true, IncludeAmbient: true}); err == nil {
		t.Fatal("Query silently returned a page whose ambient lookup failed")
	}

	restoreTable(t, s, "turn_classes")
	requireAuditBaseline(t, s, fx)
}

// TestCorruptedNoteTopicJSONFailsReads pins that an unreadable topic_ids_json
// fails Query and GetItem instead of fabricating empty topic metadata.
func TestCorruptedNoteTopicJSONFailsReads(t *testing.T) {
	s, fx := seedMetadataFixture(t)
	ctx := context.Background()
	requireLegacyBaseline(t, s, fx)

	mustExec(t, s, `UPDATE notes SET topic_ids_json='{broken' WHERE id=?`, fx.legacyNoteID)

	if _, err := s.Query(ctx, Query{ConversationID: fx.legacyConv, IncludeTurns: true}); err == nil {
		t.Fatal("Query silently returned a note with unreadable topic metadata")
	}
	if _, err := s.GetItem(ctx, fx.legacyNoteID, false); err == nil {
		t.Fatal("GetItem silently returned a note with unreadable topic metadata")
	}
}

// TestLegacyRowsWithoutSourceMetadataStayReadable pins that error propagation
// never turns legitimately empty metadata into failures and that the audit
// default still hides stale and ambient rows.
func TestLegacyRowsWithoutSourceMetadataStayReadable(t *testing.T) {
	s, fx := seedMetadataFixture(t)
	requireLegacyBaseline(t, s, fx)

	ctx := context.Background()
	page, err := s.Query(ctx, Query{ConversationID: fx.conv, IncludeTurns: true})
	if err != nil {
		t.Fatal(err)
	}
	items := pageItems(t, page)
	if _, ok := items[fx.noteID]; ok {
		t.Fatalf("stale note surfaced by default: %+v", page.Items)
	}
	if _, ok := items[fx.currentTurnID]; ok {
		t.Fatalf("ambient turn surfaced by default: %+v", page.Items)
	}
	if _, ok := items[fx.staleTurnID]; ok {
		t.Fatalf("superseded turn surfaced by default: %+v", page.Items)
	}
	if len(items) != 1 { // only the conversation item remains
		t.Fatalf("default audit page = %+v, want only the conversation", page.Items)
	}
	detail, err := s.GetItem(ctx, fx.staleTurnID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !detail.Item.Stale || len(detail.Item.DerivedFrom) != 1 || detail.Item.DerivedFrom[0] != "rev-1" {
		t.Fatalf("stale turn detail wrong: %+v", detail.Item)
	}
}
