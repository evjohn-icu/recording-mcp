package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/memory"
)

// A publisher killed between rename and SQLite commit can leave its final
// audio file behind. Only ingest's generated source names are candidates;
// uploads still being probed, decoded PCM, and other files are independent.
func (s *Service) recoverImports() error {
	entries, err := os.ReadDir(filepath.Join(s.audioDir, "imports"))
	if err != nil {
		return err
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		ext := filepath.Ext(name)
		if !entry.Type().IsRegular() || !allowedExtensions[ext] {
			continue
		}
		digest, ok := strings.CutPrefix(strings.TrimSuffix(name, ext), "import:")
		if ok && len(digest) == 32 && strings.Trim(digest, "0123456789abcdef") == "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return s.removeUnownedImports(context.Background(), names)
}

// Recheck under the same SQLite writer lock used for publication. When an
// older recording has no job payload, preserve its source conservatively.
func (s *Service) removeUnownedImports(ctx context.Context, names []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, name := range names {
		providerID := strings.TrimSuffix(name, filepath.Ext(name))
		rel := filepath.Join("imports", name)
		var owned bool
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(
			(SELECT json_extract(payload_json,'$.audio_path')=? FROM processing_jobs WHERE stage=? AND input_snapshot_id=?),
			EXISTS (SELECT 1 FROM recordings WHERE id=?))`, rel, jobproto.StageIngest, memory.ConversationID(DeviceID, providerID), memory.RecordingID(DeviceID, providerID)).Scan(&owned)
		if err != nil {
			return err
		}
		if !owned {
			if err := os.Remove(filepath.Join(s.audioDir, rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
