package consolidate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
	"recordingmcp/internal/worker"
)

type Handler struct {
	DB        *sql.DB
	Store     *memory.Store
	Generator Generator
	Model     string
}

func (h *Handler) Execute(ctx context.Context, job process.Job) (string, error) {
	if h.DB == nil || h.Store == nil {
		return "", errors.New("consolidate: store required")
	}
	var payload jobPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return "", err
	}
	r, err := Get(ctx, h.DB, payload.RegistrationID)
	if errors.Is(err, sql.ErrNoRows) {
		return h.completeStale(ctx, job, payload)
	}
	if err != nil {
		return "", err
	}
	tx, err := h.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", err
	}
	snap, err := contextbrief.BuildSnapshot(ctx, tx, r.Request)
	tx.Rollback()
	if err != nil {
		return "", err
	}
	if r.Version != payload.ExpectedVersion || snap.Result.SnapshotID != payload.SnapshotID || snap.Fingerprint() != payload.Fingerprint {
		return h.completeStale(ctx, job, payload)
	}
	if distinctConversations(snap) < 2 {
		return h.commitResult(ctx, job, payload, snap, nil, "")
	}
	if h.Generator == nil {
		return "", errors.New("consolidate generator unavailable")
	}
	modelConfig := h.Model
	state, ids := renderState(snap)
	drafts, model, err := h.Generator.Summarize(ctx, state, ids)
	if err != nil {
		return "", err
	}
	if h.Model != modelConfig {
		return h.completeStale(ctx, job, payload)
	}
	summaries, dropped := validateDrafts(snap, drafts)
	return h.commitResultWithDropped(ctx, job, payload, snap, summaries, model, dropped)
}
func (h *Handler) completeStale(ctx context.Context, job process.Job, payload jobPayload) (string, error) {
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	return completeStaleTx(ctx, tx, job, payload)
}
func completeStaleTx(ctx context.Context, tx *sql.Tx, job process.Job, payload jobPayload) (string, error) {
	if err := requireLease(ctx, tx, job); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE consolidation_requests SET status='cancelled',updated_at=? WHERE registration_id=? AND job_id=? AND status='pending'`, time.Now().UnixMilli(), payload.RegistrationID, job.ID); err != nil {
		return "", err
	}
	ref := "consolidate:stale"
	if err := process.CompleteTx(ctx, tx, job.ID, job.LeaseToken, ref, time.Now()); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return ref, worker.ErrFinalized
}
func (h *Handler) commitResult(ctx context.Context, job process.Job, payload jobPayload, snap contextbrief.Snapshot, summaries []Summary, model string) (string, error) {
	return h.commitResultWithDropped(ctx, job, payload, snap, summaries, model, 0)
}
func (h *Handler) commitResultWithDropped(ctx context.Context, job process.Job, payload jobPayload, snap contextbrief.Snapshot, summaries []Summary, model string, dropped int) (string, error) {
	// Source revalidation and lease ownership must hold in the write transaction.
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := requireLease(ctx, tx, job); err != nil {
		return "", err
	}
	r, err := get(ctx, tx, payload.RegistrationID)
	if errors.Is(err, sql.ErrNoRows) {
		return completeStaleTx(ctx, tx, job, payload)
	}
	if err != nil {
		return "", err
	}
	if r.Version != payload.ExpectedVersion {
		return completeStaleTx(ctx, tx, job, payload)
	}
	current, err := contextbrief.BuildSnapshot(ctx, tx, r.Request)
	if err != nil {
		return "", err
	}
	if current.Result.SnapshotID != payload.SnapshotID || current.Fingerprint() != payload.Fingerprint || current.Result.SnapshotID != snap.Result.SnapshotID || current.Fingerprint() != snap.Fingerprint() {
		return completeStaleTx(ctx, tx, job, payload)
	}
	result := Result{Summaries: []Summary{}, Coverage: snap.Result.Coverage, Gaps: snap.Result.Gaps, Truncated: snap.Result.Truncated, SnapshotID: snap.Result.SnapshotID, Model: model, DroppedInvalid: dropped}
	refs := snap.Sources
	if distinctConversations(snap) < 2 {
		refs = nil
		model = ""
		result.Model = ""
		result.Gaps = append(result.Gaps, contextbrief.Gap{Kind: "cross_session_sources_required", Detail: "at least two source conversations are required"})
	} else {
		result.Summaries = summaries
		if result.Summaries == nil {
			result.Summaries = []Summary{}
		}
		if len(result.Summaries) == 0 {
			refs = nil
			result.Gaps = append(result.Gaps, contextbrief.Gap{Kind: "no_valid_summaries", Detail: "no summary cites valid entries from at least two conversations"})
		}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM consolidation_sources WHERE registration_id=?`, r.ID); err != nil {
		return "", err
	}
	for _, source := range refs {
		if _, err = tx.ExecContext(ctx, `INSERT INTO consolidation_sources(registration_id,kind,source_id,source_version,conversation_id) VALUES(?,?,?,?,?)`, r.ID, source.Kind, source.SourceID, source.SourceVersion, source.ConversationID); err != nil {
			return "", err
		}
	}
	now := time.Now()
	res, err := tx.ExecContext(ctx, `UPDATE consolidations SET result_snapshot_id=?,result_json=?,result_fingerprint=?,model=?,last_enqueued_fingerprint=?,last_job_id=?,version=version+1,updated_at=? WHERE id=? AND version=?`, snap.Result.SnapshotID, string(raw), snap.Fingerprint(), model, snap.Fingerprint(), job.ID, now.UnixMilli(), r.ID, payload.ExpectedVersion)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "", errors.New("consolidate version conflict")
	}
	if _, err = tx.ExecContext(ctx, `UPDATE consolidation_requests SET status='complete',updated_at=? WHERE registration_id=? AND job_id=? AND status='pending'`, now.UnixMilli(), r.ID, job.ID); err != nil {
		return "", err
	}
	ref := "consolidate:" + r.ID
	if err = process.CompleteTx(ctx, tx, job.ID, job.LeaseToken, ref, now); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return ref, worker.ErrFinalized
}

func requireLease(ctx context.Context, tx *sql.Tx, job process.Job) error {
	var owned bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM processing_jobs WHERE id=? AND stage=? AND status='running' AND lease_token=? AND lease_expires_at>?)`, job.ID, jobproto.StageConsolidate, job.LeaseToken, time.Now().UnixMilli()).Scan(&owned)
	if err != nil {
		return err
	}
	if !owned {
		return process.ErrLeaseLost
	}
	return nil
}
