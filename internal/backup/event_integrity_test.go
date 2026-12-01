package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEventDatabaseIntegrity(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	profile := seedProfile(t, root, "home", false)
	plane := filepath.Join(profile, "plane")
	if err := os.MkdirAll(plane, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(plane, "events.db")
	db, err := openSQL(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	execSQL(t, db, `PRAGMA journal_mode=WAL`)
	execSQL(t, db, `PRAGMA wal_autocheckpoint=0`)
	execSQL(t, db, `CREATE TABLE events(id INTEGER CHECK(id > 0))`)
	execSQL(t, db, `PRAGMA wal_checkpoint(TRUNCATE)`)
	out := filepath.Join(t.TempDir(), "healthy.tgz")
	manifest, err := Create(ctx, CreateOptions{ProfilesRoot: root, Out: out, ConfirmWritersStopped: true})
	if err != nil {
		t.Fatalf("Create healthy archive: %v", err)
	}

	// Keep the connection open so the invalid row exists only in the WAL.
	execSQL(t, db, `PRAGMA ignore_check_constraints=ON`)
	execSQL(t, db, `INSERT INTO events VALUES(-1)`)
	files, err := snapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest.Files = fileEntries(files)
	archive := filepath.Join(t.TempDir(), "bad-events.tgz")
	if err := writeArchive(archive, root, files, manifest); err != nil {
		t.Fatal(err)
	}
	_, err = Verify(ctx, VerifyOptions{ProfilesRoot: root})
	if ErrorCode(err) != CodeIntegrityFailed {
		t.Fatalf("Verify: got %v, want %s", err, CodeIntegrityFailed)
	}
	_, err = Create(ctx, CreateOptions{ProfilesRoot: root, Out: filepath.Join(t.TempDir(), "bad.tgz"), ConfirmWritersStopped: true})
	if ErrorCode(err) != CodeIntegrityFailed {
		t.Fatalf("Create: got %v, want %s", err, CodeIntegrityFailed)
	}
	dest := filepath.Join(t.TempDir(), "restored")
	_, err = Restore(ctx, RestoreOptions{Archive: archive, Dest: dest, BarrierSource: root, ConfirmWritersStopped: true})
	if ErrorCode(err) != CodeIntegrityFailed {
		t.Fatalf("Restore: got %v, want %s", err, CodeIntegrityFailed)
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat restore destination: got %v, want absent", err)
	}
	after, err := snapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	if !sameSnapshot(files, after) {
		t.Fatal("validation changed files in the source profile")
	}
}
