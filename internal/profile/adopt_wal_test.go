package profile

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestAdoptLegacyPreservesCommittedWAL(t *testing.T) {
	tmp := t.TempDir()
	legacy := filepath.Join(tmp, "legacy.db")
	source, err := sql.Open("sqlite", legacy)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the writer open so its last close cannot checkpoint the fixture.
	defer source.Close()
	source.SetMaxOpenConns(1)
	if _, err := source.Exec(`CREATE TABLE entries(value TEXT)`); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := source.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode = %q, err = %v", mode, err)
	}
	if _, err := source.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	dbBefore := read(legacy)
	if _, err := source.Exec(`INSERT INTO entries VALUES ('committed in WAL')`); err != nil {
		t.Fatal(err)
	}
	walBefore := read(legacy + "-wal")
	if len(walBefore) == 0 || !bytes.Equal(dbBefore, read(legacy)) {
		t.Fatal("fixture did not leave the committed insert exclusively in the WAL")
	}
	manager, err := Open(filepath.Join(tmp, "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := manager.AdoptLegacy(context.Background(), "adopted", "adopted profile password", legacy, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dbBefore, read(legacy)) {
		t.Error("adoption changed source database bytes")
	}
	if !bytes.Equal(walBefore, read(legacy+"-wal")) {
		t.Error("adoption changed source WAL bytes")
	}
	target, err := sql.Open("sqlite", paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	var value string
	if err := target.QueryRow(`SELECT value FROM entries`).Scan(&value); err != nil || value != "committed in WAL" {
		t.Fatalf("adopted value = %q, err = %v", value, err)
	}
}
