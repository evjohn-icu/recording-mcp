package app

import (
	"context"
	"errors"
	"os"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/plane"
	"recordingmcp/internal/retention"
)

// CleanupForget removes managed external copies only after the durable DB
// redaction. Failures leave the tombstone pending for an explicit retry.
func (s *Service) CleanupForget(ctx context.Context, id string) error {
	release, err := retention.Lock(ctx, s.audioRoot, true)
	if err != nil {
		return err
	}
	defer release()
	manifest, err := s.Store.ForgetStagingManifest(ctx, id)
	if err != nil {
		return err
	}
	// Analysis staging is removed for exactly the recordings persisted with
	// the tombstone, inside the exclusive lock. The manifest list is written
	// by the redaction transaction, so this never infers a range: a legacy
	// tombstone carries '[]' and keeps its staging. A deletion failure keeps
	// the forget pending for an explicit retry.
	if err := removeAnalysisStaging(s.audioRoot, manifest.RecordingIDs); err != nil {
		return err
	}
	files, err := s.Store.PendingForgetFiles(ctx, id)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := eraseAudioFile(s.audioRoot, f.Path, f.StartByte, f.EndByte, f.RemoveFile); err != nil {
			return err
		}
		if err := s.Store.MarkForgetFileDone(ctx, id, f.Path); err != nil && !errors.Is(err, memory.ErrForgetFileNotFound) {
			return err
		}
	}
	if s.ForgetPlane != nil {
		events, err := s.ForgetPlane.Search(ctx, plane.Query{})
		if err != nil {
			return err
		}
		chosen, err := s.forgetEventIDs(ctx, events, map[string]bool{manifest.ConversationID: true}, nil)
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(chosen))
		for id := range chosen {
			ids = append(ids, id)
		}
		if len(ids) > 0 {
			if err := s.ForgetPlane.PurgeContent(ctx, ids); err != nil {
				return err
			}
		}
	}
	if index, ok := s.Semantic.(interface{ Invalidate() }); ok {
		index.Invalidate()
	}
	for _, dir := range []string{s.ManagedIndexDir, s.ManagedBackupDir} {
		if dir != "" {
			if err := clearManagedDirectory(dir); err != nil {
				return err
			}
		}
	}
	// Do not claim completion while WAL copies are still held by another
	// reader/process. The caller can retry after those readers release them.
	return s.Store.CompactAfterRedaction(ctx)
}

// removeAnalysisStaging deletes the per-recording analysis staging
// directories of exactly the affected recordings beneath the managed audio
// root. Missing directories stay a no-op; any other failure aborts cleanup so
// the forget stays pending.
func removeAnalysisStaging(rootPath string, recordingIDs []string) error {
	if rootPath == "" || len(recordingIDs) == 0 {
		return nil
	}
	root, err := os.OpenRoot(rootPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	for _, recordingID := range recordingIDs {
		if recordingID == "" {
			continue
		}
		if err := root.RemoveAll(retention.AnalysisStagingRel(recordingID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func clearManagedDirectory(path string) error {
	root, err := os.OpenRoot(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := root.RemoveAll(entry.Name()); err != nil {
			return err
		}
	}
	return nil
}
