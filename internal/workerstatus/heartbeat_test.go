package workerstatus

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"recordingmcp/internal/migrations"
)

func newDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "heartbeat.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrations.Apply(context.Background(), db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	return db
}

func TestHeartbeatReportsGeneratorAndStaleness(t *testing.T) {
	db := newDB(t)
	if _, err := db.Exec(migrations.ProcessingRuntimeDDL); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := WriteHeartbeat(context.Background(), db, Heartbeat{WorkerID: "w", PID: 123, Stages: []string{"extract"}, GeneratorEnabled: true}, now); err != nil {
		t.Fatal(err)
	}
	got, err := ReadHeartbeats(context.Background(), db, now.Add(time.Second), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].Alive || !got[0].GeneratorEnabled {
		t.Fatalf("heartbeat=%+v", got)
	}
	got, err = ReadHeartbeats(context.Background(), db, now.Add(time.Minute), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Alive {
		t.Fatal("stale worker reported alive")
	}
}

func TestHeartbeatCapabilities(t *testing.T) {
	db := newDB(t)
	now := time.Now()
	if err := WriteHeartbeat(context.Background(), db, Heartbeat{
		WorkerID: "w-cap", PID: 7, Stages: []string{"ingest", "asr", "consolidate"},
		GeneratorEnabled: false, ASRProvider: "doubao", ASRAvailable: true, EmbedProvider: "hash",
		ConsolidateEnabled: true, ConsolidateAvailable: true,
	}, now); err != nil {
		t.Fatal(err)
	}
	got, err := ReadHeartbeats(context.Background(), db, now.Add(time.Second), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("heartbeats=%d", len(got))
	}
	h := got[0]
	if h.ASRProvider != "doubao" || !h.ASRAvailable || h.EmbedProvider != "hash" {
		t.Fatalf("capabilities=%+v", h)
	}
	if !h.ConsolidateEnabled || !h.ConsolidateAvailable {
		t.Fatalf("consolidate capability lost on read: %+v", h)
	}

	// Availability is reported per stage: a configured generator without the
	// claimed consolidate stage stays enabled but unavailable.
	if err := WriteHeartbeat(context.Background(), db, Heartbeat{
		WorkerID: "w-cap", PID: 7, Stages: []string{"ingest", "asr"},
		ConsolidateEnabled: true, ConsolidateAvailable: false,
	}, now); err != nil {
		t.Fatal(err)
	}
	got, err = ReadHeartbeats(context.Background(), db, now.Add(time.Second), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !got[0].ConsolidateEnabled || got[0].ConsolidateAvailable {
		t.Fatalf("stageless consolidate heartbeat=%+v", got[0])
	}

	// A row written before migration v20 keeps the column defaults.
	if _, err := db.ExecContext(context.Background(),
		`INSERT OR REPLACE INTO worker_heartbeats(worker_id,pid,stages_json,generator_enabled,last_seen_at) VALUES('legacy',1,'["extract"]',0,?)`,
		now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	got, err = ReadHeartbeats(context.Background(), db, now.Add(time.Second), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range got {
		if h.WorkerID == "legacy" {
			if h.ASRProvider != "" || h.ASRAvailable || h.EmbedProvider != "" {
				t.Fatalf("legacy defaults=%+v", h)
			}
			if h.ConsolidateEnabled || h.ConsolidateAvailable {
				t.Fatalf("legacy consolidate defaults=%+v", h)
			}
			return
		}
	}
	t.Fatal("legacy heartbeat missing")
}
