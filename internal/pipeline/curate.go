package pipeline

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/memorylink"
	"recordingmcp/internal/process"
	"recordingmcp/internal/semantic"
	"recordingmcp/internal/worker"
)

// defaultCuratorTimeout bounds one external curator run. The curator is an
// agent that reads the memory library through MCP and writes a proposal file,
// so a single run is minutes, not milliseconds.
const defaultCuratorTimeout = 15 * time.Minute

// maxCuratorOutputBytes caps how much of the curator command's output is kept
// for the job error message.
const maxCuratorOutputBytes = 4 << 10

// CurateHandler publishes bounded current-note input for the built-in curator.
// External MCP commands retain their DB scope. Both paths recheck sources,
// write proposed links and complete the job in one lease-guarded transaction.
type CurateHandler struct {
	DB               *sql.DB
	DBPath           string        // absolute database path, handed to the command as CONTEXT_DB
	Command          string        // shell command; empty means curation is skipped
	Timeout          time.Duration // 0 uses defaultCuratorTimeout
	Model            string        // recorded in memory_links.model
	Semantic         semantic.SemanticRetriever
}

// Execute implements worker.Executor. It reads conversation_id and
// annotation_version from the job payload, runs the curator and stores the
// accepted proposals. An unconfigured command is not an error: the job
// completes with a skipped result so operators can see why nothing ran. A job
// whose annotation_version no longer matches the conversation is stale work:
// it completes as skipped without running the curator or writing anything, and
// the version is re-checked after the run so a job superseded mid-run also
// writes nothing.
func (h *CurateHandler) Execute(ctx context.Context, job process.Job) (string, error) {
	if h.DB == nil {
		return "", errors.New("pipeline: CurateHandler.DB is required")
	}
	var payload jobproto.CuratePayload
	if err := json.Unmarshal([]byte(job.PayloadJSON), &payload); err != nil {
		return "", fmt.Errorf("pipeline: decode curate payload: %w", err)
	}
	if payload.ConversationID == "" {
		return "", errors.New("pipeline: curate payload.conversation_id is required")
	}
	// The version is compared verbatim, exactly as enqueueCurate emits it.
	// Anything else is a malformed hand-built payload (publish only writes
	// auto-<hash>), so it fails loudly instead of being mistaken for staleness
	// or leaking a padded value into the result ref and curator environment.
	version := payload.AnnotationVersion
	if strings.TrimSpace(version) == "" {
		return "", errors.New("pipeline: curate payload.annotation_version is required")
	}
	if version != strings.TrimSpace(version) {
		return "", errors.New("pipeline: curate payload.annotation_version must not carry surrounding whitespace")
	}
	if strings.TrimSpace(h.Command) == "" {
		return "curate:" + version + "+skipped:no-command", nil
	}
	current, err := currentAnnotationVersion(ctx, h.DB, payload.ConversationID)
	if err != nil {
		return "", err
	}
	if current != version {
		return "curate:" + version + "+skipped:superseded", nil
	}

	input, err := BuildCuratorInput(ctx, h.DB, payload.ConversationID, version, h.Semantic)
	if err != nil {
		return "", err
	}
	output, workDir, err := h.runCurator(ctx, input)
	if workDir != "" {
		defer os.RemoveAll(workDir)
	}
	if err != nil {
		return "", err
	}

	proposals, err := memorylink.DecodeProposalFile(filepath.Join(workDir, "proposals.json"))
	if err != nil {
		return "", fmt.Errorf("pipeline: read curator proposals: %w (command output: %s)", err, output)
	}
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	finish := func(ref string) (string, error) {
		if err := process.CompleteTx(ctx, tx, job.ID, job.LeaseToken, ref, time.Now()); err != nil {
			return "", err
		}
		if err := tx.Commit(); err != nil {
			return "", err
		}
		return ref, worker.ErrFinalized
	}
	current, err = currentAnnotationVersion(ctx, tx, payload.ConversationID)
	if err != nil {
		return "", err
	}
	if current != version {
		return finish("curate:" + version + "+skipped:source-changed")
	}
	sources, err := readCuratorSources(ctx, tx, payload.ConversationID)
	if err != nil {
		return "", err
	}
	if curatorHash(sources) != input.sourceManifest {
		return finish("curate:" + version + "+skipped:source-changed")
	}
	// External commands keep the public validator's scope, while every cited
	// source is rechecked for current speech inside the commit transaction.
	for _, p := range proposals {
		for _, id := range []string{p.FromTopicID, p.ToTopicID} {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topics WHERE id=?)`, id).Scan(&exists); err != nil {
				return "", err
			}
			if !exists {
				return finish("curate:" + version + "+skipped:source-changed")
			}
		}
		for _, id := range p.EvidenceTurnIDs {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turns t WHERE t.id=? AND `+memory.CurrentSpeechTurnPredicate("t")+` AND NOT EXISTS(SELECT 1 FROM turn_classes tc WHERE tc.turn_id=t.id AND tc.class='ambient'))`, id).Scan(&exists); err != nil {
				return "", err
			}
			if !exists {
				return finish("curate:" + version + "+skipped:source-changed")
			}
		}
	}
	validated, err := memorylink.ValidateTopicLinks(ctx, tx, proposals)
	if err != nil {
		return "", fmt.Errorf("pipeline: validate curator proposals: %w", err)
	}
	accepted := 0
	for _, v := range validated {
		if v.Status == memorylink.LinkStatusValidated {
			accepted++
		}
	}
	stored, err := memorylink.InsertLinksTx(ctx, tx, h.Model, validated, time.Now())
	if err != nil {
		return "", fmt.Errorf("pipeline: store curator proposals: %w", err)
	}
	written := 0
	for _, l := range stored {
		if l.Outcome == memorylink.LinkInserted || l.Outcome == memorylink.LinkRefreshed {
			written++
		}
	}
	return finish("curate:" + version + "+proposals:" + strconv.Itoa(accepted) + "+rejected:" + strconv.Itoa(len(validated)-accepted) + "+written:" + strconv.Itoa(written))
}

// currentAnnotationVersion reads the annotation version currently stored for
// a conversation. A missing conversation is an error; callers skip a job
// only when the conversation exists under a different version.
func currentAnnotationVersion(ctx context.Context, db curatorQueryer, conversationID string) (string, error) {
	var version string
	err := db.QueryRowContext(ctx, `SELECT annotation_version FROM conversations WHERE id = ?`, conversationID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("pipeline: curate conversation not found: %s", conversationID)
	}
	if err != nil {
		return "", fmt.Errorf("pipeline: read curate annotation version: %w", err)
	}
	return version, nil
}

// runCurator executes the configured command in a scratch directory with
// CONTEXT_DB, CONTEXT_PROPOSALS, CONTEXT_CURATE_CONVERSATION and
// CONTEXT_CURATE_VERSION in the environment. It returns the capped combined
// output plus the scratch directory (empty only when the directory could not
// be created); the caller removes that directory and reads proposals.json
// from it, so cleanup never guesses a path.
func (h *CurateHandler) runCurator(ctx context.Context, input CuratorInput) (string, string, error) {
	dir, err := os.MkdirTemp("", "context-curate-")
	if err != nil {
		return "", "", fmt.Errorf("pipeline: create curator work dir: %w", err)
	}
	proposalsPath := filepath.Join(dir, "proposals.json")
	candidatesPath := filepath.Join(dir, "candidates.json")
	data, err := json.Marshal(input)
	if err != nil {
		return "", dir, err
	}
	if len(data) > maxCuratorInputBytes {
		return "", dir, errors.New("curator input exceeds 2 MiB")
	}
	if err = os.WriteFile(candidatesPath, data, 0600); err != nil {
		return "", dir, err
	}
	timeout := h.Timeout
	if timeout <= 0 {
		timeout = defaultCuratorTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "sh", "-c", h.Command)
	// The command may spawn children of its own (MCP clients under
	// scripts/run-curator.sh): killing the shell alone would orphan them with
	// the output pipes inherited, and Run would wait for pipe EOF past the
	// deadline. Put the shell in its own process group so cancellation kills
	// the whole tree, and bound Wait so even an escaped pipe holder cannot
	// stall the handler indefinitely.
	cmd.SysProcAttr = curatorSysProcAttr()
	cmd.Cancel = func() error { return killCuratorProcessTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = append(os.Environ(),
		"CONTEXT_DB="+h.DBPath,
		"CONTEXT_PROPOSALS="+proposalsPath,
		"CONTEXT_CURATE_CONVERSATION="+input.ConversationID,
		"CONTEXT_CURATE_VERSION="+input.AnnotationVersion,
		"CONTEXT_CURATE_INPUT="+candidatesPath,
	)
	out := &cappedBuffer{limit: maxCuratorOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		if runCtx.Err() != nil {
			return out.String(), dir, fmt.Errorf("pipeline: curator command timed out after %s (output: %s)", timeout, out.String())
		}
		return out.String(), dir, fmt.Errorf("pipeline: curator command failed: %w (output: %s)", err, out.String())
	}
	return out.String(), dir, nil
}

// enqueueCurate schedules the curate stage for one committed publish version.
// The idempotency key pairs the conversation with the published annotation
// version, so replaying a publish enqueues no second curation while the version
// is unchanged and a new version always gets its own run.
func enqueueCurate(ctx context.Context, db *sql.DB, conversationID, version string) error {
	payload, err := json.Marshal(jobproto.CuratePayload{ConversationID: conversationID, AnnotationVersion: version})
	if err != nil {
		return fmt.Errorf("pipeline: encode curate payload: %w", err)
	}
	spec := process.Spec{
		Stage:           jobproto.StageCurate,
		InputSnapshotID: conversationID,
		IdempotencyKey:  "curate|" + conversationID + "|" + version,
		PayloadJSON:     string(payload),
		MaxAttempts:     3,
	}
	if _, _, err := process.Enqueue(ctx, db, spec, time.Now()); err != nil {
		return fmt.Errorf("pipeline: enqueue curate: %w", err)
	}
	return nil
}

// cappedBuffer keeps at most limit bytes and silently drops the rest, so a
// chatty command cannot exhaust memory while its output is only used for error
// reporting.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if remaining := b.limit - b.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		b.buf.Write(p)
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return b.buf.String() }
