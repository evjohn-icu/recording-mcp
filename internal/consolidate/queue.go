package consolidate

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
)

type jobPayload struct {
	RegistrationID  string `json:"registration_id"`
	ExpectedVersion int64  `json:"expected_version"`
	SnapshotID      string `json:"snapshot_id"`
	Fingerprint     string `json:"fingerprint"`
	RequestID       string `json:"request_id"`
}

func canonicalPayload(p jobPayload) []byte {
	b, _ := json.Marshal(map[string]any{"registration_id": p.RegistrationID, "expected_version": p.ExpectedVersion, "snapshot_id": p.SnapshotID, "fingerprint": p.Fingerprint, "request_id": p.RequestID})
	return b
}
func Enqueue(ctx context.Context, db *sql.DB, store *memory.Store, id, requestID string, now time.Time) (string, bool, error) {
	return enqueue(ctx, db, store, id, requestID, now, nil)
}

func enqueueAuto(ctx context.Context, db *sql.DB, store *memory.Store, selected Registration, snapshot contextbrief.Snapshot, now time.Time) (string, bool, error) {
	fingerprint := snapshot.Fingerprint()
	requestID := fmt.Sprintf("auto:%s:v%d:%s", fingerprint, selected.Version, hash([]byte(selected.LastJobID))[:12])
	expected := jobPayload{ExpectedVersion: selected.Version, SnapshotID: snapshot.Result.SnapshotID, Fingerprint: fingerprint}
	return enqueue(ctx, db, store, selected.ID, requestID, now, &expected)
}

func enqueue(ctx context.Context, db *sql.DB, store *memory.Store, id, requestID string, now time.Time, automatic *jobPayload) (string, bool, error) {
	if len(requestID) < 1 || len(requestID) > 128 {
		return "", false, errors.New("consolidation request_id must be 1–128 printable ASCII characters")
	}
	for _, r := range requestID {
		if r < 32 || r > 126 {
			return "", false, errors.New("consolidation request_id must be 1–128 printable ASCII characters")
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	r, err := get(ctx, tx, id)
	if automatic != nil && errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	// The auto-only authorization check belongs to the same write transaction
	// as snapshot validation and all queue/request/bookkeeping writes.
	if automatic != nil && (!r.AutoMaintain || r.Version != automatic.ExpectedVersion) {
		return "", false, nil
	}
	snap, err := contextbrief.BuildSnapshot(ctx, tx, r.Request)
	if err != nil {
		return "", false, err
	}
	p := jobPayload{RegistrationID: id, ExpectedVersion: r.Version, SnapshotID: snap.Result.SnapshotID, Fingerprint: snap.Fingerprint(), RequestID: requestID}
	if automatic != nil && (p.SnapshotID != automatic.SnapshotID || p.Fingerprint != automatic.Fingerprint) {
		return "", false, nil
	}
	data := canonicalPayload(p)
	digest := hash(data)
	var previousHash, previousJob string
	err = tx.QueryRowContext(ctx, `SELECT payload_sha256,job_id FROM consolidation_requests WHERE registration_id=? AND request_id=?`, id, requestID).Scan(&previousHash, &previousJob)
	if err == nil {
		if previousHash != digest {
			return "", false, ErrRequestConflict
		}
		return previousJob, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	var active, activePayload string
	err = tx.QueryRowContext(ctx, `SELECT j.id,j.payload_json FROM processing_jobs j JOIN consolidation_requests cr ON cr.job_id=j.id WHERE cr.registration_id=? AND j.stage=? AND j.status IN ('queued','running','retry_wait') AND json_extract(j.payload_json,'$.expected_version')=? AND json_extract(j.payload_json,'$.snapshot_id')=? AND json_extract(j.payload_json,'$.fingerprint')=? ORDER BY j.created_at,j.id LIMIT 1`, id, jobproto.StageConsolidate, p.ExpectedVersion, p.SnapshotID, p.Fingerprint).Scan(&active, &activePayload)
	if err == nil {
		var spec jobPayload
		if json.Unmarshal([]byte(activePayload), &spec) == nil && spec.ExpectedVersion == p.ExpectedVersion && spec.SnapshotID == p.SnapshotID && spec.Fingerprint == p.Fingerprint {
			if _, err = tx.ExecContext(ctx, `INSERT INTO consolidation_requests(registration_id,request_id,payload_sha256,job_id,status,created_at,updated_at) VALUES(?,?,?,?,'pending',?,?)`, id, requestID, digest, active, now.UnixMilli(), now.UnixMilli()); err != nil {
				return "", false, err
			}
			if err = tx.Commit(); err != nil {
				return "", false, err
			}
			return active, false, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	// The durable request row owns replay; a fresh queue identity prevents a
	// deleted registration from reviving an earlier cancelled queue record.
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", false, err
	}
	job, inserted, err := process.EnqueueTx(ctx, tx, process.Spec{Stage: jobproto.StageConsolidate, InputSnapshotID: p.SnapshotID, IdempotencyKey: "consolidate|" + id + "|" + hex.EncodeToString(nonce[:]), PayloadJSON: string(data), MaxAttempts: 3}, now)
	if err != nil {
		return "", false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO consolidation_requests(registration_id,request_id,payload_sha256,job_id,status,created_at,updated_at) VALUES(?,?,?,?,'pending',?,?)`, id, requestID, digest, job, now.UnixMilli(), now.UnixMilli()); err != nil {
		return "", false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE consolidations SET last_enqueued_fingerprint=?,last_job_id=?,updated_at=?,auto_checked_at=? WHERE id=?`, p.Fingerprint, job, now.UnixMilli(), now.UnixMilli(), id); err != nil {
		return "", false, err
	}
	if err = tx.Commit(); err != nil {
		return "", false, err
	}
	return job, inserted, nil
}
func ScanAuto(ctx context.Context, db *sql.DB, store *memory.Store, now time.Time, limit int) ([]string, error) {
	if limit <= 0 {
		return []string{}, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM consolidations WHERE auto_maintain=1 ORDER BY auto_checked_at,id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	jobs := []string{}
	for _, id := range ids {
		func() {
			defer func() {
				if _, e := db.ExecContext(ctx, `UPDATE consolidations SET auto_checked_at=? WHERE id=?`, now.UnixMilli(), id); e != nil {
					log.Printf("consolidate scan cursor: %v", e)
				}
			}()
			r, e := Get(ctx, db, id)
			if e != nil {
				log.Printf("consolidate scan: %v", e)
				return
			}
			tx, e := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if e != nil {
				log.Printf("consolidate scan: %v", e)
				return
			}
			snap, e := contextbrief.BuildSnapshot(ctx, tx, r.Request)
			tx.Rollback()
			if e != nil {
				log.Printf("consolidate scan: %v", e)
				return
			}
			fingerprint := snap.Fingerprint()
			// A failed automatic job stays terminal for its unchanged source snapshot;
			// changed sources receive a new fingerprint and can be maintained again.
			if r.LastJobID != "" {
				job, e := process.Get(ctx, db, r.LastJobID)
				if e != nil {
					log.Printf("consolidate scan job: %v", e)
					return
				}
				if job.Status == "queued" || job.Status == "running" || job.Status == "retry_wait" {
					return
				}
				var cancelled bool
				if e := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM consolidation_requests WHERE registration_id=? AND job_id=? AND status='cancelled')`, id, r.LastJobID).Scan(&cancelled); e != nil {
					log.Printf("consolidate scan request: %v", e)
					return
				}
				if fingerprint == r.LastEnqueuedFingerprint && !cancelled && job.Status != "cancelled" {
					return
				}
				if job.Status == "failed" && fingerprint == r.LastEnqueuedFingerprint {
					return
				}
			}
			job, inserted, e := enqueueAuto(ctx, db, store, r, snap, now)
			if e != nil {
				log.Printf("consolidate scan enqueue: %v", e)
				return
			}
			if inserted {
				jobs = append(jobs, job)
			}
		}()
	}
	return jobs, nil
}
