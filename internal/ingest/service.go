package ingest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/asrprovider"
	"recordingmcp/internal/audioanalysis"
	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/process"
)

// allowedExtensions is the pre-filter. ffprobe still has to prove the bytes are
// audio: a whitelisted extension alone is not evidence.
var allowedExtensions = map[string]bool{
	".wav": true, ".m4a": true, ".mp3": true, ".aac": true,
	".flac": true, ".ogg": true, ".opus": true,
}

// Service imports audio and runs the ingest/asr worker stages.
type Service struct {
	store     *memory.Store
	db        *sql.DB
	audioDir  string
	decoder   Decoder
	trans     asrprovider.Transcriber
	provider  string
	model     string
	resource  string
	revision  string
	now       func() time.Time
	importJID string
	audio     *audioanalysis.Store
	audioCfg  *audioanalysis.Config
	// audioStages is the optional effective-claim-stage gate (Config.AudioStages).
	audioStages func(context.Context) (map[string]bool, error)
}

// New builds the importer. The audio directory is resolved once so a later
// working-directory change cannot move the containment root.
func New(cfg Config) (*Service, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	audioDir, err := filepath.Abs(cfg.AudioDir)
	if err != nil {
		return nil, fmt.Errorf("ingest: resolve audio dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(audioDir, "imports"), 0o700); err != nil {
		return nil, fmt.Errorf("ingest: create imports dir: %w", err)
	}
	revision := strings.TrimSpace(cfg.TranscriptRevision)
	if revision == "" {
		revision = DefaultTranscriptRevision
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	s := &Service{
		store: cfg.Store, db: cfg.DB, audioDir: audioDir, decoder: cfg.Decoder,
		trans: cfg.Transcription, provider: strings.ToLower(strings.TrimSpace(cfg.ASRProvider)),
		model: cfg.ASRModel, resource: cfg.ASRResourceID, revision: revision, now: now,
		audio: audioanalysis.NewStore(cfg.DB), audioCfg: cfg.Audio, audioStages: cfg.AudioStages,
	}
	if err := s.recoverImports(); err != nil {
		return nil, fmt.Errorf("ingest: recover imports: %w", err)
	}
	return s, nil
}

// Decoder exposes the configured decoder for diagnostics.
func (s *Service) Decoder() Decoder { return s.decoder }

// effectiveAudioStages reports the stages some worker claims right now, or nil
// when no gate is configured: the legacy rule of queueing every configured
// capability then applies.
func (s *Service) effectiveAudioStages(ctx context.Context) (map[string]bool, error) {
	if s.audioStages == nil {
		return nil, nil
	}
	return s.audioStages(ctx)
}

func (s *Service) decoderOrErr() (Decoder, error) {
	if s.decoder == nil {
		return nil, &Error{Code: "decoder_unavailable", Message: "audio decoder is not configured", Action: "install ffmpeg/ffprobe or restart with --ffmpeg/--ffprobe", Status: 503, FatalFlag: true}
	}
	return s.decoder, nil
}

func (s *Service) asrReady() error {
	if s.provider == "" || s.provider == "off" || s.trans == nil {
		return &Error{
			Code: "asr_unavailable", Message: "音频导入未启用：未配置 ASR", Status: 409,
			Action: "设置 ASR_PROVIDER=doubao 并提供 VOLC_API_KEY，或设置 ASR_PROVIDER=ark|qwen|whisper 使用本地模型，或使用明确的 fixture 演示模式",
		}
	}
	return nil
}

// ImportReadiness checks configuration only; it never probes models or networks.
func (s *Service) ImportReadiness() error {
	if err := s.asrReady(); err != nil {
		return err
	}
	_, err := s.decoderOrErr()
	return err
}

type ingestPayload struct {
	ConversationID         string `json:"conversation_id"`
	RecordingID            string `json:"recording_id"`
	ProviderRecordingID    string `json:"provider_recording_id"`
	ProviderConversationID string `json:"provider_conversation_id"`
	DeviceID               string `json:"device_id"`
	AudioPath              string `json:"audio_path"`
	SourceSHA256           string `json:"source_sha256"`
	DurationMS             int64  `json:"duration_ms"`
	FileName               string `json:"file_name"`
}

type asrPayload struct {
	ConversationID         string `json:"conversation_id"`
	RecordingID            string `json:"recording_id"`
	ProviderRecordingID    string `json:"provider_recording_id"`
	ProviderConversationID string `json:"provider_conversation_id"`
	DeviceID               string `json:"device_id"`
	PCMPath                string `json:"pcm_path"`
	SourceSHA256           string `json:"source_sha256"`
	DurationMS             int64  `json:"duration_ms"`
}

// Import streams one upload into the private audio directory, probes it and
// queues exactly one ingest job. Unsupported or unreadable files write no row.
func (s *Service) Import(ctx context.Context, r io.Reader, filename string, size int64) (ImportResult, error) {
	if err := s.asrReady(); err != nil {
		return ImportResult{}, err
	}
	name := filepath.Base(strings.TrimSpace(filename))
	ext := strings.ToLower(filepath.Ext(name))
	if name == "" || name == "." || !allowedExtensions[ext] {
		return ImportResult{}, &Error{
			Code: "unsupported_format", Message: "不支持的音频格式", Status: 415,
			Action: "请上传 wav/m4a/mp3/aac/flac/ogg/opus 音频",
		}
	}
	decoder, err := s.decoderOrErr()
	if err != nil {
		return ImportResult{}, err
	}
	importsDir := filepath.Join(s.audioDir, "imports")
	tmp, err := os.CreateTemp(importsDir, ".tmp-upload-*")
	if err != nil {
		return ImportResult{}, fmt.Errorf("ingest: create upload: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(r, MaxUploadBytes+1))
	if err == nil && written <= MaxUploadBytes && size <= MaxUploadBytes {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return ImportResult{}, fmt.Errorf("ingest: write upload: %w", err)
	}
	if closeErr != nil {
		return ImportResult{}, fmt.Errorf("ingest: close upload: %w", closeErr)
	}
	if written > MaxUploadBytes || (size > 0 && size > MaxUploadBytes) {
		return ImportResult{}, &Error{
			Code: "file_too_large", Message: "音频文件超过 2 GiB", Status: 413,
			Action: "请先压缩或裁剪音频后再上传",
		}
	}
	if written == 0 {
		return ImportResult{}, &Error{Code: "empty_file", Message: "上传的音频为空", Status: 400, Action: "请选择包含音频内容的文件"}
	}
	info, err := decoder.Probe(ctx, tmpName)
	if err != nil {
		return ImportResult{}, &Error{
			Code: "invalid_audio", Message: "无法识别音频内容", Status: 422,
			Action: "请确认文件是完整的音频，或先用 ffmpeg 转码", Err: err,
		}
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	providerID := "import:" + sum[:32]
	deviceID := DeviceID
	conversationID := memory.ConversationID(deviceID, providerID)
	recordingID := memory.RecordingID(deviceID, providerID)

	// memory.Open starts BEGIN IMMEDIATE. All publishers recheck the identity
	// under this writer lock before touching its final path.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ImportResult{}, err
	}
	defer tx.Rollback()
	var blocked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM forget_tombstones WHERE recording_id=? OR conversation_id=?) OR EXISTS(SELECT 1 FROM profile_control WHERE id=1 AND retired=1)`, recordingID, conversationID).Scan(&blocked); err != nil {
		return ImportResult{}, err
	}
	if blocked {
		return ImportResult{}, barrierError("upload identity is permanently forgotten or retired")
	}
	// Duplicate: the same bytes were already accepted. Return the existing
	// ids and job without writing anything.
	if existing, jobID, err := existingImport(ctx, tx, conversationID, recordingID, sum); err != nil {
		return ImportResult{}, err
	} else if existing {
		return ImportResult{
			ConversationID: conversationID, RecordingID: recordingID, JobID: jobID,
			Duplicate: true, Audio: info, FileName: name, Bytes: written,
		}, nil
	}

	audioRel := filepath.Join("imports", providerID+ext)
	audioAbs := filepath.Join(s.audioDir, audioRel)
	payload, err := json.Marshal(ingestPayload{
		ConversationID: conversationID, RecordingID: recordingID,
		ProviderRecordingID: providerID, ProviderConversationID: providerID,
		DeviceID: deviceID, AudioPath: audioRel, SourceSHA256: sum,
		DurationMS: info.DurationMS, FileName: name,
	})
	if err != nil {
		return ImportResult{}, err
	}
	if _, err := s.store.EnsurePendingRecordingTx(ctx, tx, memory.PendingRecording{
		DeviceID: deviceID, ProviderConversationID: providerID, ProviderRecordingID: providerID,
		Title: name, SourceFile: name, SourceSHA256: sum, SourceBytes: written, DurationMS: info.DurationMS,
	}); err != nil {
		return ImportResult{}, err
	}
	jobID, _, err := process.EnqueueTx(ctx, tx, process.Spec{
		Stage:           jobproto.StageIngest,
		InputSnapshotID: conversationID,
		IdempotencyKey:  "ingest|" + providerID + "|" + sum,
		PayloadJSON:     string(payload),
		MaxAttempts:     3,
	}, s.now())
	if err != nil {
		return ImportResult{}, err
	}
	dir, err := os.Open(importsDir)
	if err != nil {
		return ImportResult{}, err
	}
	defer dir.Close()
	if err := os.Rename(tmpName, audioAbs); err != nil {
		return ImportResult{}, fmt.Errorf("ingest: store upload: %w", err)
	}
	// Flush the directory entry before allowing SQLite to persist a reference.
	if err = dir.Sync(); err != nil {
		tx.Rollback()
	} else {
		err = tx.Commit()
	}
	if err != nil {
		// Cancellation or a rejected commit releases the writer lock. A
		// concurrent retry may own this path by the time we reacquire it.
		cleanup := s.removeUnownedImports(context.WithoutCancel(ctx), []string{filepath.Base(audioAbs)})
		return ImportResult{}, errors.Join(err, cleanup)
	}
	return ImportResult{
		ConversationID: conversationID, RecordingID: recordingID, JobID: jobID,
		Audio: info, FileName: name, Bytes: written,
	}, nil
}

// existingImport reports whether the stable conversation already exists and
// returns its queued ingest job id when one is present.
func existingImport(ctx context.Context, tx *sql.Tx, conversationID, recordingID, sha string) (bool, string, error) {
	var bound string
	err := tx.QueryRowContext(ctx, `SELECT recording_id FROM conversations WHERE id=?`, conversationID).Scan(&bound)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if bound != recordingID {
		return false, "", fmt.Errorf("%w: conversation %s is bound to %s", memory.ErrImportConflict, conversationID, bound)
	}
	var storedSHA string
	if err := tx.QueryRowContext(ctx, `SELECT source_sha256 FROM recordings WHERE id=?`, recordingID).Scan(&storedSHA); err != nil {
		return false, "", err
	}
	if storedSHA != sha {
		return false, "", fmt.Errorf("%w: same identity with different bytes", memory.ErrImportConflict)
	}
	var jobID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE idempotency_key=?`, "ingest|import:"+sha[:32]+"|"+sha).Scan(&jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, jobID, nil
}

// rowQuerier covers *sql.DB and *sql.Tx for checks that run both outside and
// inside the write transaction.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// barrierError is the ingest-side projection of the shared forget/retirement
// barrier. It is fatal: a forgotten or retired source must never be re-imported.
func barrierError(detail string) *Error {
	return &Error{
		Code:      audioanalysis.CodeBarrierBlocked,
		Status:    409,
		Message:   "录音已遗忘或档案已退役，回放拒绝",
		Action:    "该录音已被永久遗忘，无需重新导入",
		FatalFlag: true,
		Err:       audioanalysis.NewError(audioanalysis.CodeBarrierBlocked, false, detail),
	}
}

// committedIngest reports whether the pinned asr job of this import
// (`asr|<providerRecordingID>|<sourceSHA>`) already exists, so a replayed
// attempt returns the original success reference instead of re-decoding and
// clobbering the committed sync row and audio DAG. Barrier precedence: when
// the source was forgotten or retired (or its recording row was scrubbed) the
// original barrier error is returned and the scrubbed job is never treated as
// a replay success.
func committedIngest(ctx context.Context, q rowQuerier, p ingestPayload) (bool, error) {
	recordingID := memory.RecordingID(p.DeviceID, p.ProviderRecordingID)
	var tombstones int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM forget_tombstones WHERE recording_id=?`, recordingID).Scan(&tombstones); err != nil {
		return false, err
	}
	if tombstones > 0 {
		return false, barrierError("the recording has a permanent-forget tombstone")
	}
	var retired int
	if err := q.QueryRowContext(ctx, `SELECT retired FROM profile_control WHERE id=1`).Scan(&retired); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if retired == 1 {
		return false, barrierError("the profile is retired")
	}
	var recordings int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM recordings WHERE id=?`, recordingID).Scan(&recordings); err != nil {
		return false, err
	}
	if recordings == 0 {
		return false, barrierError("the recording no longer exists")
	}
	var jobID string
	err := q.QueryRowContext(ctx,
		`SELECT id FROM processing_jobs WHERE idempotency_key=?`,
		"asr|"+p.ProviderRecordingID+"|"+p.SourceSHA256).Scan(&jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// RunIngestJob decodes the stored upload to PCM, records the sync_recording and
// queues the ASR stage. It is idempotent: a replay whose asr job already exists
// returns the original success reference, and the heartbeat read plus the audio
// plan generation each run exactly once outside the write transaction.
func (s *Service) RunIngestJob(ctx context.Context, job process.Job) (string, error) {
	var p ingestPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &p); err != nil {
		return "", &Error{Code: "invalid_job_payload", Message: "ingest job payload is not valid JSON", FatalFlag: true, Err: err}
	}
	if p.ConversationID == "" || p.ProviderRecordingID == "" || p.AudioPath == "" {
		return "", &Error{Code: "invalid_job_payload", Message: "ingest job payload is incomplete", FatalFlag: true}
	}
	// The replay checkpoint runs before the decode so a crash replay after a
	// committed attempt (or after a VAD reconfiguration) cannot overwrite the
	// committed sync/DAG state.
	if committed, err := committedIngest(ctx, s.db, p); err != nil {
		return "", err
	} else if committed {
		return "ingested:" + p.ConversationID, nil
	}
	audioAbs, err := s.resolve(p.AudioPath)
	if err != nil {
		return "", &Error{Code: "audio_source_missing", Message: "导入的音频文件不可用", FatalFlag: true, Err: err}
	}
	decoder, err := s.decoderOrErr()
	if err != nil {
		return "", err
	}
	pcmRel := filepath.Join("imports", p.ProviderRecordingID+".pcm")
	pcmAbs := filepath.Join(s.audioDir, pcmRel)
	if err := decoder.ToPCM(ctx, audioAbs, pcmAbs); err != nil {
		return "", &Error{Code: "decode_failed", Message: "音频解码失败", Action: "确认 ffmpeg 可读取该文件；损坏文件请重新上传", Err: err}
	}
	st, err := os.Stat(pcmAbs)
	if err != nil {
		return "", fmt.Errorf("ingest: stat pcm: %w", err)
	}
	durationMS := p.DurationMS
	if durationMS <= 0 {
		durationMS = st.Size() / 32
	}
	// The heartbeat read and the plan generation each run once outside the
	// write transaction: with SetMaxOpenConns(1) the same database cannot
	// serve a nested query from inside the transaction. A heartbeat failure
	// fails this attempt so the queue retries it.
	claimable, err := s.effectiveAudioStages(ctx)
	if err != nil {
		return "", err
	}
	plans, err := s.audioPlans(ctx, p.RecordingID, p.SourceSHA256, pcmRel, claimable)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(asrPayload{
		ConversationID: p.ConversationID, RecordingID: p.RecordingID,
		ProviderRecordingID: p.ProviderRecordingID, ProviderConversationID: p.ProviderConversationID,
		DeviceID: p.DeviceID, PCMPath: pcmRel, SourceSHA256: p.SourceSHA256, DurationMS: durationMS,
	})
	if err != nil {
		return "", err
	}
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Re-check the replay checkpoint at transaction start: a forget, a
	// retirement or a concurrent first attempt may have committed since the
	// pre-decode check. The barrier takes precedence over the replay success.
	if committed, err := committedIngest(ctx, tx, p); err != nil {
		return "", err
	} else if committed {
		return "ingested:" + p.ConversationID, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sync_recordings(recording_id,owner,device_id,state,total_chunks,total_samples,stitched_path,transcript_revision,transcription_state,updated_at)
		VALUES(?,?,?,'downloaded',1,?,?,?,'pending',?)
		ON CONFLICT(recording_id) DO UPDATE SET state='downloaded', total_chunks=1, total_samples=excluded.total_samples,
			stitched_path=excluded.stitched_path, transcript_revision=excluded.transcript_revision,
			transcription_state='pending', last_error=NULL, updated_at=excluded.updated_at`,
		p.ProviderRecordingID, ImportOwner, p.DeviceID, durationMS*16, pcmAbs, s.revision, now.UnixMilli()); err != nil {
		return "", err
	}
	audioJobs := map[string]string{}
	for _, plan := range plans {
		if plan.capability == audioanalysis.CapabilityDiarization {
			continue // needs the ASR job id
		}
		jobID, err := s.enqueueAudioTx(ctx, tx, p.RecordingID, plan, nonEmptyDependencies())
		if err != nil {
			return "", err
		}
		audioJobs[plan.capability] = jobID
	}
	asrJobID, _, err := process.EnqueueTx(ctx, tx, process.Spec{
		Stage:           jobproto.StageASR,
		InputSnapshotID: p.ConversationID,
		IdempotencyKey:  "asr|" + p.ProviderRecordingID + "|" + p.SourceSHA256,
		PayloadJSON:     string(payload),
		MaxAttempts:     3,
		Dependencies:    nonEmptyDependencies(audioJobs[audioanalysis.CapabilityVAD]),
	}, now)
	if err != nil {
		return "", err
	}
	for _, plan := range plans {
		if plan.capability != audioanalysis.CapabilityDiarization {
			continue
		}
		if _, err := s.enqueueAudioTx(ctx, tx, p.RecordingID, plan, nonEmptyDependencies(asrJobID)); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return "ingested:" + p.ConversationID, nil
}

// RunASRJob transcribes one PCM file and hands each result to the existing
// memory ingestion path. Partial results from an interrupted attempt are
// replayed idempotently by IngestTranscript.
func (s *Service) RunASRJob(ctx context.Context, job process.Job) (string, error) {
	var p asrPayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &p); err != nil {
		return "", &Error{Code: "invalid_job_payload", Message: "asr job payload is not valid JSON", FatalFlag: true, Err: err}
	}
	if p.ConversationID == "" || p.ProviderRecordingID == "" || p.PCMPath == "" {
		return "", &Error{Code: "invalid_job_payload", Message: "asr job payload is incomplete", FatalFlag: true}
	}
	attempt := asrAttempt{service: s, job: &job, recordingID: p.ProviderRecordingID}
	if err := attempt.check(ctx, s.db); err != nil {
		return "", err
	}
	if s.trans == nil {
		action := "设置 ASR_PROVIDER=doubao 并提供 VOLC_API_KEY"
		switch s.provider {
		case "whisper":
			action = "确认 .venv-whisper 可用、Whisper 模型已下载且 GPU 显存足够后重试"
		case "local":
			action = "确认所选后端的 Python 环境可用、本地模型已下载且 GPU 显存足够后重试"
		case "ark", "qwen":
			action = "确认 .venv-asr 可用、本地模型已下载且 GPU 显存足够后重试"
		}
		return "", &Error{Code: "asr_unavailable", Message: "ASR provider is not configured", Action: action, FatalFlag: true}
	}
	pcmAbs, err := s.resolve(p.PCMPath)
	if err != nil {
		return "", &Error{Code: "audio_source_missing", Message: "PCM 文件不可用", FatalFlag: true, Err: err}
	}
	meta := asrprovider.MetaBasis{
		DeviceID: p.DeviceID, RecordingID: p.ProviderRecordingID, ConversationID: p.ProviderConversationID,
		Revision: s.revision, SourceAudioSHA256: p.SourceSHA256,
	}
	if strings.TrimSpace(s.model) != "" {
		meta.Model = new(s.model)
	}
	if strings.TrimSpace(s.resource) != "" {
		meta.ResourceID = new(s.resource)
	}
	chunker, chunked := s.trans.(asrprovider.ChunkTranscriber)
	if !chunked {
		return s.runASRWholeFile(ctx, attempt, meta, pcmAbs)
	}
	durationMS := p.DurationMS
	if info, statErr := os.Stat(pcmAbs); statErr == nil && info.Size() > 0 {
		if computed := info.Size() / 32; computed > 0 {
			durationMS = computed
		}
	}
	windowMS, overlapMS := int64(30000), int64(0)
	if planner, ok := s.trans.(interface{ WindowPlan() (int64, int64) }); ok {
		windowMS, overlapMS = planner.WindowPlan()
	}
	plan, err := asrprovider.PlanWindows(durationMS, windowMS, overlapMS)
	if err != nil {
		return "", &Error{Code: "asr_plan_failed", Message: "无法规划转写窗口", Action: "检查 --asr-window-ms/--asr-overlap-ms 配置", FatalFlag: true, Err: err}
	}
	// source_attachments is the checkpoint: an active attachment for the
	// current revision means that window is already paid for.
	existing, intervals, err := s.loadASRWindows(ctx, memory.RecordingID(p.DeviceID, p.ProviderRecordingID), s.revision)
	if err != nil {
		return "", &Error{Code: "ingest_failed", Message: "无法读取已提交窗口", Err: err}
	}
	// The skip set is keyed by segment index, so the stored window bounds must
	// match the current plan. A changed --asr-window-ms/--asr-overlap-ms would
	// otherwise skip audio that was never decoded and still report done.
	planned := make(map[int][2]int64, len(plan))
	for _, window := range plan {
		planned[window.Index] = [2]int64{window.StartMS, window.EndMS}
	}
	for index, bounds := range existing {
		if want, ok := planned[index]; !ok || want != bounds {
			return "", &Error{
				Code: "asr_plan_mismatch", Message: "已提交窗口与当前窗口配置不一致",
				Action:    "恢复原来的 --asr-window-ms/--asr-overlap-ms，重启 Worker 后重试该失败任务；永久遗忘不能用于重新处理",
				FatalFlag: true,
			}
		}
	}
	completed := 0
	skip := make([]int, 0, len(plan))
	for _, window := range plan {
		if bounds, ok := existing[window.Index]; ok && bounds == planned[window.Index] {
			completed++
			skip = append(skip, window.Index)
		}
	}
	coverage := unionCoverage(intervals)
	const finished = `total_chunks=?, completed_chunks=?, coverage_ms=?, state='ingested', transcription_state='done', last_error=NULL`
	if completed == len(plan) && len(plan) > 0 {
		if err := attempt.update(ctx, finished, len(plan), completed, coverage); err != nil {
			return "", err
		}
		return fmt.Sprintf("asr:%d", completed), nil
	}
	if err := attempt.update(ctx, `total_chunks=?, completed_chunks=?, coverage_ms=?, transcription_state='partial', last_error=NULL`, len(plan), completed, coverage); err != nil {
		return "", err
	}
	err = chunker.TranscribeChunks(ctx, pcmAbs, meta, skip, func(result asrinput.Result) error {
		if err := attempt.ingest(ctx, result); err != nil {
			return err
		}
		if index := windowIndex(result.Source.SegmentID); index > 0 {
			existing[index] = [2]int64{result.Source.SegmentOffsetMS, result.Source.SegmentOffsetMS + result.Source.SegmentDurationMS}
		}
		intervals = append(intervals, [2]int64{result.Source.SegmentOffsetMS, result.Source.SegmentOffsetMS + result.Source.SegmentDurationMS})
		completed++
		coverage = unionCoverage(intervals)
		return attempt.update(ctx, `completed_chunks=?, coverage_ms=?`, completed, coverage)
	})
	if err != nil {
		if ctx.Err() != nil {
			// Cancellation keeps transcription_state='partial' so a restart
			// resumes instead of treating committed windows as failed work.
			return "", ctx.Err()
		}
		if writeErr := attempt.markFailed(ctx, completed, err); writeErr != nil {
			return "", writeErr
		}
		code, message, action := s.asrFailureDetails(err)
		return "", &Error{Code: code, Message: message, Action: action, Err: err}
	}
	if err := attempt.update(ctx, finished, len(plan), completed, coverage); err != nil {
		return "", err
	}
	return fmt.Sprintf("asr:%d", completed), nil
}

// runASRWholeFile keeps the all-at-once path for providers without window
// callbacks (doubao, fixture) and still records the progress projection.
func (s *Service) runASRWholeFile(ctx context.Context, attempt asrAttempt, meta asrprovider.MetaBasis, pcmAbs string) (string, error) {
	results, err := s.trans.Transcribe(ctx, pcmAbs, meta)
	if err != nil {
		if writeErr := attempt.update(ctx, `transcription_state='failed', last_error=?`, err.Error()); writeErr != nil {
			return "", writeErr
		}
		code, message, action := s.asrFailureDetails(err)
		return "", &Error{Code: code, Message: message, Action: action, Err: err}
	}
	intervals := make([][2]int64, 0, len(results))
	for _, result := range results {
		if err := attempt.ingest(ctx, result); err != nil {
			if writeErr := attempt.update(ctx, `transcription_state='failed', last_error=?`, err.Error()); writeErr != nil {
				return "", writeErr
			}
			return "", &Error{Code: "ingest_failed", Message: "转写结果写入失败", Err: err}
		}
		intervals = append(intervals, [2]int64{result.Source.SegmentOffsetMS, result.Source.SegmentOffsetMS + result.Source.SegmentDurationMS})
	}
	if err := attempt.update(ctx, `state='ingested', transcription_state='done', total_chunks=?, completed_chunks=?, failed_chunks=0, coverage_ms=?, last_error=NULL`, len(results), len(results), unionCoverage(intervals)); err != nil {
		return "", err
	}
	return fmt.Sprintf("asr:%d", len(results)), nil
}

// asrFailureDetails maps a typed runner error onto an actionable message. The
// code lands in processing_attempts.error_json and the UI action line.
func (s *Service) asrFailureDetails(err error) (code, message, action string) {
	var runner *asrprovider.RunnerError
	if errors.As(err, &runner) {
		switch runner.Code {
		case "asr_oom":
			return "asr_oom", "GPU 显存不足", "显存不足：关闭其他 GPU 进程或改用 ARK/更小窗口后重试"
		case "asr_model_load_failed":
			return "asr_model_load_failed", "本机 ASR 模型加载失败", "确认钉住模型已下载（scripts/fetch-local-models.sh）后重试"
		case "asr_timeout":
			return "asr_timeout", "本机 ASR 超时", "检查 GPU 状态或调大 ASR_WINDOW_TIMEOUT 后重试"
		}
	}
	action = "检查 ASR 凭据与网络后重试"
	if asrprovider.IsLocalProvider(s.provider) {
		action = "确认 .venv-asr 可用、本地模型已下载且 GPU 显存足够后重试"
	}
	return "asr_failed", "语音转写失败", action
}

func (s *Service) loadASRWindows(ctx context.Context, attachmentRecordingID, revision string) (map[int][2]int64, [][2]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT segment_id, result_json FROM source_attachments WHERE recording_id=? AND transcript_revision=? AND active=1`, attachmentRecordingID, revision)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	windows := map[int][2]int64{}
	var intervals [][2]int64
	for rows.Next() {
		var segmentID, resultJSON string
		if err := rows.Scan(&segmentID, &resultJSON); err != nil {
			return nil, nil, err
		}
		var result asrinput.Result
		if err := json.Unmarshal([]byte(resultJSON), &result); err != nil {
			return nil, nil, fmt.Errorf("ingest: decode stored ASR window %s: %w", segmentID, err)
		}
		start, end := result.Source.SegmentOffsetMS, result.Source.SegmentOffsetMS+result.Source.SegmentDurationMS
		if index := windowIndex(segmentID); index > 0 {
			windows[index] = [2]int64{start, end}
		}
		if end > start {
			intervals = append(intervals, [2]int64{start, end})
		}
	}
	return windows, intervals, rows.Err()
}

func windowIndex(segmentID string) int {
	var index int
	if _, err := fmt.Sscanf(segmentID, "segment-%d", &index); err != nil {
		return 0
	}
	return index
}

// unionCoverage returns the length covered by at least one interval. Overlapping
// windows must not be summed: coverage is a claim about audio, not work.
func unionCoverage(intervals [][2]int64) int64 {
	if len(intervals) == 0 {
		return 0
	}
	ordered := append([][2]int64(nil), intervals...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i][0] == ordered[j][0] {
			return ordered[i][1] < ordered[j][1]
		}
		return ordered[i][0] < ordered[j][0]
	})
	var total int64
	current := ordered[0]
	for _, interval := range ordered[1:] {
		if interval[0] > current[1] {
			total += current[1] - current[0]
			current = interval
			continue
		}
		if interval[1] > current[1] {
			current[1] = interval[1]
		}
	}
	return total + current[1] - current[0]
}

// markFailed records a failed attempt without destroying the
// committed progress: any committed window means the recording is partial and
// resumable, not failed. failed_chunks counts the window that broke the run.
func (a asrAttempt) markFailed(ctx context.Context, completed int, cause error) error {
	state := "failed"
	if completed > 0 {
		state = "partial"
	}
	failedInc := ""
	var runner *asrprovider.RunnerError
	if errors.As(cause, &runner) && runner.Index > 0 {
		failedInc = ", failed_chunks=failed_chunks+1"
	}
	return a.update(ctx, `transcription_state=?, last_error=?`+failedInc, state, cause.Error())
}

// resolve maps a stored relative audio path to an absolute file inside the
// audio root, refusing traversal and symlinks.
func (s *Service) resolve(rel string) (string, error) {
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("ingest: audio path %q escapes the audio root", rel)
	}
	full := filepath.Join(s.audioDir, clean)
	if !strings.HasPrefix(full, s.audioDir+string(filepath.Separator)) {
		return "", fmt.Errorf("ingest: audio path %q escapes the audio root", rel)
	}
	info, err := os.Lstat(full)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("ingest: audio path %q is not a regular file", rel)
	}
	return full, nil
}
