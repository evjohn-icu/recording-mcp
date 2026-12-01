// Package consolidate persists proposed summaries of explicitly selected current sources.
package consolidate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/retention"
)

var ErrVersionConflict = errors.New("consolidation version conflict")
var ErrRequestConflict = errors.New("consolidation request conflict")

type Registration struct {
	ID                      string               `json:"id"`
	Request                 contextbrief.Request `json:"request"`
	AutoMaintain            bool                 `json:"auto_maintain"`
	Version                 int64                `json:"version"`
	ResultSnapshotID        string               `json:"-"`
	ResultJSON              string               `json:"-"`
	ResultFingerprint       string               `json:"-"`
	Model                   string               `json:"-"`
	LastEnqueuedFingerprint string               `json:"-"`
	LastJobID               string               `json:"-"`
}
type View struct {
	ID           string               `json:"id"`
	Request      contextbrief.Request `json:"request"`
	AutoMaintain bool                 `json:"auto_maintain"`
	Version      int64                `json:"version"`
	Status       string               `json:"status"`
	Stale        bool                 `json:"stale,omitempty"`
	StaleReason  string               `json:"stale_reason,omitempty"`
	Result       *Result              `json:"result,omitempty"`
	Model        string               `json:"model,omitempty"`
}

// queryer is the read surface the registration helpers need; every caller
// passes a *sql.Tx or *sql.DB, so no contextbrief dependency is required here.
type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const registrationColumns = `id,request_json,version,auto_maintain,result_snapshot_id,result_json,result_fingerprint,model,last_enqueued_fingerprint,last_job_id`

func hash(raw []byte) string { s := sha256.Sum256(raw); return hex.EncodeToString(s[:]) }
func get(ctx context.Context, q queryer, id string) (Registration, error) {
	var r Registration
	var request string
	err := q.QueryRowContext(ctx, `SELECT `+registrationColumns+` FROM consolidations WHERE id=?`, id).Scan(&r.ID, &request, &r.Version, &r.AutoMaintain, &r.ResultSnapshotID, &r.ResultJSON, &r.ResultFingerprint, &r.Model, &r.LastEnqueuedFingerprint, &r.LastJobID)
	if err != nil {
		return r, err
	}
	err = json.Unmarshal([]byte(request), &r.Request)
	return r, err
}
func Get(ctx context.Context, db *sql.DB, id string) (Registration, error) { return get(ctx, db, id) }
func Create(ctx context.Context, db *sql.DB, req contextbrief.Request, auto bool, now time.Time) (Registration, error) {
	req, err := contextbrief.NormalizeRequest(req)
	if err != nil {
		return Registration{}, err
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return Registration{}, err
	}
	id := "consolidation:" + hash(raw)[:16]
	_, err = db.ExecContext(ctx, `INSERT INTO consolidations(id,request_json,auto_maintain,created_at,updated_at) VALUES(?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, id, string(raw), auto, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return Registration{}, err
	}
	return Get(ctx, db, id)
}
func UpdateAutoMaintain(ctx context.Context, db *sql.DB, id string, auto bool, expectedVersion int64, now time.Time) (Registration, error) {
	res, err := db.ExecContext(ctx, `UPDATE consolidations SET auto_maintain=?,version=version+1,updated_at=? WHERE id=? AND version=?`, auto, now.UnixMilli(), id, expectedVersion)
	if err != nil {
		return Registration{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Registration{}, err
	}
	if n != 1 {
		return Registration{}, ErrVersionConflict
	}
	return Get(ctx, db, id)
}
func Delete(ctx context.Context, db *sql.DB, id string, expectedVersion int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := get(ctx, tx, id)
	if err != nil {
		return err
	}
	if r.Version != expectedVersion {
		return ErrVersionConflict
	}
	jobIDs, err := retention.ConsolidationJobIDsTx(ctx, tx, id)
	if err != nil {
		return err
	}
	if err = scrubDeletedJobs(ctx, tx, jobIDs, time.Now()); err != nil {
		return err
	}
	for _, table := range []string{"consolidation_sources", "consolidation_requests"} {
		if _, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE registration_id=?`, id); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM consolidations WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}
func status(ctx context.Context, q queryer, r Registration) (string, error) {
	var active bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM processing_jobs j JOIN consolidation_requests cr ON cr.job_id=j.id WHERE cr.registration_id=? AND j.stage='consolidate' AND j.status IN ('queued','running','retry_wait'))`, r.ID).Scan(&active); err != nil {
		return "", err
	}
	if active {
		return "pending", nil
	}
	var latest string
	err := q.QueryRowContext(ctx, `SELECT j.status FROM processing_jobs j JOIN consolidation_requests cr ON cr.job_id=j.id WHERE cr.registration_id=? ORDER BY j.created_at DESC,j.id DESC LIMIT 1`, r.ID).Scan(&latest)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if latest == "failed" {
		return "failed", nil
	}
	if r.ResultJSON != "" {
		var result Result
		if json.Unmarshal([]byte(r.ResultJSON), &result) == nil {
			for _, gap := range result.Gaps {
				if gap.Kind == "cross_session_sources_required" {
					return "empty", nil
				}
			}
		}
		return "ready", nil
	}
	return "empty", nil
}
func registrationView(ctx context.Context, q queryer, r Registration) (View, error) {
	s, err := status(ctx, q, r)
	return View{ID: r.ID, Request: r.Request, AutoMaintain: r.AutoMaintain, Version: r.Version, Status: s}, err
}
func List(ctx context.Context, db *sql.DB, limit int) ([]View, error) {
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	rows, err := db.QueryContext(ctx, `SELECT id,request_json,version,auto_maintain FROM consolidations ORDER BY updated_at DESC,id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	regs := []Registration{}
	for rows.Next() {
		var r Registration
		var raw string
		if err = rows.Scan(&r.ID, &raw, &r.Version, &r.AutoMaintain); err != nil {
			rows.Close()
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &r.Request); err != nil {
			rows.Close()
			return nil, err
		}
		regs = append(regs, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	// Inspect only the terminal empty-state marker; never load result text.
	const listHasBody = `SELECT CASE WHEN result_json='' THEN 0 WHEN NOT json_valid(result_json) THEN 1 ELSE NOT EXISTS(SELECT 1 FROM json_each(result_json,'$.gaps') g WHERE json_extract(g.value,'$.kind')='cross_session_sources_required') END FROM consolidations WHERE id=?`
	out := make([]View, 0, len(regs))
	for _, r := range regs { // Status is queried without loading persisted result text.
		var hasBody bool
		if err = db.QueryRowContext(ctx, listHasBody, r.ID).Scan(&hasBody); err != nil {
			return nil, err
		}
		v, err := registrationView(ctx, db, r)
		if err != nil {
			return nil, err
		}
		if v.Status == "empty" && hasBody {
			v.Status = "ready"
		}
		out = append(out, v)
	}
	return out, nil
}
func Current(ctx context.Context, store *memory.Store, db *sql.DB, id string, now time.Time) (View, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return View{}, err
	}
	defer tx.Rollback()
	r, err := get(ctx, tx, id)
	if err != nil {
		return View{}, err
	}
	v, err := registrationView(ctx, tx, r)
	if err != nil {
		return View{}, err
	}
	v.Model = r.Model
	if r.ResultFingerprint == "" {
		return v, nil
	}
	snap, err := contextbrief.BuildSnapshot(ctx, tx, r.Request)
	if err != nil {
		return View{}, err
	}
	refs := []contextbrief.SourceRef{}
	rows, err := tx.QueryContext(ctx, `SELECT kind,source_id,source_version,conversation_id FROM consolidation_sources WHERE registration_id=? ORDER BY kind,source_id`, id)
	if err != nil {
		return View{}, err
	}
	for rows.Next() {
		var ref contextbrief.SourceRef
		if err = rows.Scan(&ref.Kind, &ref.SourceID, &ref.SourceVersion, &ref.ConversationID); err != nil {
			rows.Close()
			return View{}, err
		}
		refs = append(refs, ref)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return View{}, err
	}
	var result Result
	valid := json.Unmarshal([]byte(r.ResultJSON), &result) == nil
	if valid {
		for _, s := range result.Summaries {
			if s.AssertionState != "proposed" {
				valid = false
			}
		}
	}
	// Empty results carry no manifest; their live snapshot and fingerprint
	// still determine whether the recorded gap is current.
	empty := valid && len(result.Summaries) == 0 && len(refs) == 0
	if !valid || r.ResultSnapshotID != snap.Result.SnapshotID || r.ResultFingerprint != snap.Fingerprint() || (!empty && (contextbrief.Snapshot{Sources: refs}).Fingerprint() != r.ResultFingerprint) || (!empty && distinctConversations(snap) < 2) {
		v.Stale = true
		v.StaleReason = "sources_changed"
		v.Result = nil
		return v, nil
	}
	if len(result.Summaries) > 0 || len(result.Gaps) > 0 {
		v.Result = &result
	}
	return v, nil
}
