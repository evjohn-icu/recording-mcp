package audioanalysis

// Read models shared with the app layer. The app layer maps a missing
// desired job onto its own "not_requested" projection; database errors are
// returned unchanged so the caller keeps its error mapping.

import (
	"context"
	"database/sql"
	"errors"
)

// DesiredJob is the desired audio-analysis job of one recording capability:
// the processing job the read projection reports status for.
type DesiredJob struct {
	ID     string
	Status string
}

// DesiredJobStatus resolves the desired job of one recording capability.
// Found is false when the recording has no desired job for the capability.
func (s *Store) DesiredJobStatus(ctx context.Context, recordingID, capability string) (DesiredJob, bool, error) {
	var job DesiredJob
	err := s.DB.QueryRowContext(ctx,
		`SELECT j.id,j.status FROM audio_analysis_heads h JOIN processing_jobs j ON j.id=h.desired_job_id
		 WHERE h.recording_id=? AND h.capability=?`, recordingID, capability).Scan(&job.ID, &job.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return DesiredJob{}, false, nil
	}
	if err != nil {
		return DesiredJob{}, false, err
	}
	return job, true, nil
}
