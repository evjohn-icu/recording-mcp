package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var ErrForgetFileNotFound = errors.New("forget file manifest entry not found")

func (s *Store) PendingForgetIDs(ctx context.Context) ([]string, error) {
	return idsFromQuery(ctx, s.db, `SELECT id FROM forget_tombstones WHERE status='pending_external_cleanup' ORDER BY created_at,id`)
}

type ForgetStagingManifest struct {
	ConversationID string
	RecordingIDs   []string
}

func (s *Store) ForgetStagingManifest(ctx context.Context, tombstoneID string) (ForgetStagingManifest, error) {
	var manifest ForgetStagingManifest
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT conversation_id,affected_recordings_json FROM forget_tombstones WHERE id=?`, tombstoneID).Scan(&manifest.ConversationID, &raw)
	if err != nil {
		return manifest, err
	}
	if err := json.Unmarshal([]byte(raw), &manifest.RecordingIDs); err != nil {
		return manifest, fmt.Errorf("forget staging manifest: %w", err)
	}
	return manifest, nil
}

type ForgetFileCleanup struct {
	Path               string
	StartByte, EndByte int64
	RemoveFile         bool
}

func (s *Store) PendingForgetFiles(ctx context.Context, tombstoneID string) ([]ForgetFileCleanup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path,COALESCE(start_byte,0),COALESCE(end_byte,0),remove_file FROM forget_files WHERE tombstone_id=? AND done=0 ORDER BY path`, tombstoneID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []ForgetFileCleanup
	for rows.Next() {
		var f ForgetFileCleanup
		if err := rows.Scan(&f.Path, &f.StartByte, &f.EndByte, &f.RemoveFile); err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, rows.Err()
}

// RetainsTurn includes historical revisions when checking whether an external
// copy lost its source during redaction.
func (s *Store) RetainsTurn(ctx context.Context, turnID string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turns WHERE id=?)`, turnID).Scan(&exists)
	return exists, err
}

var ErrRetentionReaders = errors.New("database readers still hold old WAL pages; retry cleanup")

func (s *Store) CompactAfterRedaction(ctx context.Context) error {
	var busy, pages, checkpointed int
	if err := s.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &pages, &checkpointed); err != nil {
		return err
	}
	if busy != 0 {
		return ErrRetentionReaders
	}
	_, err := s.db.ExecContext(ctx, `VACUUM`)
	return err
}
