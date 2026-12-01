package workerstatus

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

const stageHeartbeatWindow = 30 * time.Second

// LiveStages returns the union of stages claimed by workers seen within 30 seconds.
func LiveStages(ctx context.Context, db *sql.DB, now time.Time) (map[string]bool, error) {
	stages := map[string]bool{}
	_, err := scanLiveStages(ctx, db, now.Add(-stageHeartbeatWindow).UnixMilli(), func(stage string) bool {
		stages[stage] = true
		return false
	})
	if err != nil {
		return nil, err
	}
	return stages, nil
}

// StageHasLiveClaimer checks the calling transaction's snapshot before it updates jobs.
func StageHasLiveClaimer(ctx context.Context, tx *sql.Tx, stage string, nowMS int64) (bool, error) {
	return scanLiveStages(ctx, tx, nowMS-stageHeartbeatWindow.Milliseconds(), func(claimed string) bool {
		return claimed == stage
	})
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// scanLiveStages stops as soon as visit returns true. Malformed stage lists are skipped.
func scanLiveStages(ctx context.Context, q queryer, sinceMS int64, visit func(string) bool) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT stages_json FROM worker_heartbeats WHERE last_seen_at >= ?`, sinceMS)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		var stages []string
		if err := json.Unmarshal(raw, &stages); err != nil {
			continue
		}
		for _, stage := range stages {
			if visit(stage) {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}
