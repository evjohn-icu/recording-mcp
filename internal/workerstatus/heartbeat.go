// Package workerstatus records worker capabilities and liveness.
package workerstatus

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type Heartbeat struct {
	WorkerID         string   `json:"worker_id"`
	PID              int      `json:"pid"`
	Stages           []string `json:"stages"`
	GeneratorEnabled bool     `json:"generator_enabled"`
	ASRProvider      string   `json:"asr_provider,omitempty"`
	ASRAvailable     bool     `json:"asr_available"`
	GPUName          string   `json:"gpu_name,omitempty"`
	VRAMTotalMB      int      `json:"vram_total_mb"`
	VRAMFreeMB       int      `json:"vram_free_mb"`
	ASRDevice        string   `json:"asr_device,omitempty"`
	ASRDtype         string   `json:"asr_dtype,omitempty"`
	ASRError         string   `json:"asr_error,omitempty"`
	EmbedProvider    string   `json:"embed_provider,omitempty"`
	// ConsolidateEnabled reports the configured cross-session consolidation
	// generator (non-off); ConsolidateAvailable reports this worker can
	// actually run the consolidate stage. They are distinct because a
	// generator without the stage (or the reverse) cannot maintain
	// consolidations.
	ConsolidateEnabled   bool      `json:"consolidate_enabled"`
	ConsolidateAvailable bool      `json:"consolidate_available"`
	LastSeenAt           time.Time `json:"last_seen_at"`
	Alive                bool      `json:"alive"`
}

func WriteHeartbeat(ctx context.Context, db *sql.DB, h Heartbeat, now time.Time) error {
	stages, err := json.Marshal(h.Stages)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO worker_heartbeats(worker_id,pid,stages_json,generator_enabled,asr_provider,asr_available,gpu_name,vram_total_mb,vram_free_mb,asr_device,asr_dtype,asr_error,embed_provider,consolidate_enabled,consolidate_available,last_seen_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(worker_id) DO UPDATE SET pid=excluded.pid,stages_json=excluded.stages_json,generator_enabled=excluded.generator_enabled,asr_provider=excluded.asr_provider,asr_available=excluded.asr_available,gpu_name=excluded.gpu_name,vram_total_mb=excluded.vram_total_mb,vram_free_mb=excluded.vram_free_mb,asr_device=excluded.asr_device,asr_dtype=excluded.asr_dtype,asr_error=excluded.asr_error,embed_provider=excluded.embed_provider,consolidate_enabled=excluded.consolidate_enabled,consolidate_available=excluded.consolidate_available,last_seen_at=excluded.last_seen_at`, h.WorkerID, h.PID, string(stages), boolInt(h.GeneratorEnabled), h.ASRProvider, boolInt(h.ASRAvailable), h.GPUName, h.VRAMTotalMB, h.VRAMFreeMB, h.ASRDevice, h.ASRDtype, h.ASRError, h.EmbedProvider, boolInt(h.ConsolidateEnabled), boolInt(h.ConsolidateAvailable), now.UnixMilli())
	return err
}

func RemoveHeartbeat(ctx context.Context, db *sql.DB, workerID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM worker_heartbeats WHERE worker_id=?`, workerID)
	return err
}

func ReadHeartbeats(ctx context.Context, db *sql.DB, now time.Time, staleAfter time.Duration) ([]Heartbeat, error) {
	rows, err := db.QueryContext(ctx, `SELECT worker_id,pid,stages_json,generator_enabled,asr_provider,asr_available,gpu_name,vram_total_mb,vram_free_mb,asr_device,asr_dtype,asr_error,embed_provider,consolidate_enabled,consolidate_available,last_seen_at FROM worker_heartbeats ORDER BY worker_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Heartbeat
	for rows.Next() {
		var h Heartbeat
		var raw string
		var enabled, asrAvailable, consolidateEnabled, consolidateAvailable int
		var stamp int64
		if err := rows.Scan(&h.WorkerID, &h.PID, &raw, &enabled, &h.ASRProvider, &asrAvailable,
			&h.GPUName, &h.VRAMTotalMB, &h.VRAMFreeMB, &h.ASRDevice, &h.ASRDtype, &h.ASRError,
			&h.EmbedProvider, &consolidateEnabled, &consolidateAvailable, &stamp); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(raw), &h.Stages)
		h.GeneratorEnabled = enabled != 0
		h.ASRAvailable = asrAvailable != 0
		h.ConsolidateEnabled = consolidateEnabled != 0
		h.ConsolidateAvailable = consolidateAvailable != 0
		if stamp != 0 {
			h.LastSeenAt = time.UnixMilli(stamp)
		}
		h.Alive = now.Sub(h.LastSeenAt) <= staleAfter
		out = append(out, h)
	}
	return out, rows.Err()
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// LastSeen returns the timestamp of a worker's last heartbeat.
func LastSeen(ctx context.Context, db *sql.DB, workerID string) (time.Time, error) {
	var stamp int64
	err := db.QueryRowContext(ctx, `SELECT last_seen_at FROM worker_heartbeats WHERE worker_id=?`, workerID).Scan(&stamp)
	return time.UnixMilli(stamp), err
}
