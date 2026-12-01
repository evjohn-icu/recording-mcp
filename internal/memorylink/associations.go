// Package memorylink validates, stores and reviews evidence-backed topic links.
package memorylink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"recordingmcp/internal/memory"
)

// LinkStatus values recorded by ValidateTopicLinks and stored in memory_links.
// Validation only classifies a proposal as accepted ("validated") or rejected;
// InsertLinks stores accepted proposals as "proposed" suggestions awaiting
// human review, because the curator never merges automatically. ReviewLink
// later moves rows between "proposed", "confirmed" and "rejected".
const (
	LinkStatusValidated = "validated"

	// LinkStatusProposed marks a stored suggestion that no human has reviewed.
	LinkStatusProposed = "proposed"
	// LinkStatusConfirmed marks a suggestion a human accepted; it still does
	// not change any topic, it only records the verdict.
	LinkStatusConfirmed = "confirmed"
	// LinkStatusRejected marks a suggestion a human dismissed or revoked.
	// Rejected rows are kept for audit.
	LinkStatusRejected = "rejected"
)

// Review actions accepted by ReviewLink.
const (
	ReviewConfirm = "confirm"
	ReviewReject  = "reject"
	ReviewReopen  = "reopen"
)

// maxLinkReasonRunes bounds the free-text reason of a link proposal.
const maxLinkReasonRunes = 500

// Input bounds for a curator proposal file. The only enqueuer of this
// shape is an external agent, so an unbounded file must fail closed.
const (
	maxProposalFileBytes        = 4 << 20 // 4 MiB
	maxProposalsPerFile         = 500
	maxEvidenceTurnsPerProposal = 100
	// idQueryChunk bounds one SQL IN (...) bind-parameter list, so an
	// accepted file can never exceed SQLITE_MAX_VARIABLE_NUMBER (32766 in
	// modernc.org/sqlite@v1.60.1) however the accepted ids distribute.
	idQueryChunk = 500
)

// topicLinkRelations is the closed set of relations allowed between two topics.
var topicLinkRelations = map[string]bool{
	"same_topic":    true,
	"follow_up":     true,
	"contradiction": true,
	"update":        true,
}

// symmetricLinkRelations are the relations whose meaning does not depend on
// endpoint order. Their link identity is derived from the endpoints in
// canonical (ascending id) order, so a mirrored proposal folds onto the same
// row. follow_up and update are directed and keep their given order.
var symmetricLinkRelations = map[string]bool{
	"same_topic":    true,
	"contradiction": true,
}

// canonicalLinkEndpoints returns the endpoints in canonical order for a
// symmetric relation and the given order for a directed one.
func canonicalLinkEndpoints(relation, fromID, toID string) (string, string) {
	if symmetricLinkRelations[relation] && toID < fromID {
		return toID, fromID
	}
	return fromID, toID
}

// LinkProposal is one association an agent proposes between two memory records.
// For the topic_link kind FromTopicID and ToTopicID name existing topics and
// EvidenceTurnIDs lists the turns supporting the association. The JSON tags are
// the wire format of a curator proposal file (docs/associations.md).
type LinkProposal struct {
	Kind            string   `json:"kind"`
	FromTopicID     string   `json:"from_topic_id"`
	ToTopicID       string   `json:"to_topic_id"`
	Relation        string   `json:"relation"`
	Reason          string   `json:"reason"`
	EvidenceTurnIDs []string `json:"evidence_turn_ids"`
	Confidence      float64  `json:"confidence"`
}

// ProposalFile is the top-level shape of a curator proposal file.
type ProposalFile struct {
	Proposals []LinkProposal `json:"proposals"`
}

// DecodeProposalFile reads a curator proposal file, rejecting unknown fields
// and any trailing content so a malformed input fails loudly instead of
// silently producing zero proposals. The file must be a regular file of at
// most maxProposalFileBytes: the bound is enforced while reading, not only by
// the stat snapshot, and invalid UTF-8 is rejected instead of being silently
// rewritten by the JSON decoder.
func DecodeProposalFile(path string) ([]LinkProposal, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("proposal file %s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info.Size() > maxProposalFileBytes {
		return nil, fmt.Errorf("proposal file is %d bytes, exceeds the %d byte limit", info.Size(), maxProposalFileBytes)
	}
	// The stat size is only a snapshot, so the bound is enforced while reading:
	// a file that grows past the limit still fails closed.
	data, err := io.ReadAll(io.LimitReader(f, maxProposalFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxProposalFileBytes {
		return nil, fmt.Errorf("proposal file exceeds the %d byte limit", maxProposalFileBytes)
	}
	if !utf8.Valid(data) {
		return nil, errors.New("proposal file is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var file ProposalFile
	if err := dec.Decode(&file); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("proposal file has trailing content after the top-level object")
	}
	if len(file.Proposals) > maxProposalsPerFile {
		return nil, fmt.Errorf("proposal file has %d proposals, exceeds the %d proposal limit", len(file.Proposals), maxProposalsPerFile)
	}
	return file.Proposals, nil
}

// ValidatedLink is a proposal together with the outcome of evidence
// validation. Status is "validated" when the proposal passed every rule and
// "rejected" otherwise; RejectionReason is only meaningful for rejected links.
type ValidatedLink struct {
	LinkProposal
	Status          string
	RejectionReason string
}

// MemoryLink is one persisted memory_links row. FromKind/FromID and
// ToKind/ToID identify the two endpoints, EvidenceTurnIDs is the decoded
// evidence list and CreatedAt is derived from the unix-millisecond column.
// FromTitle/ToTitle carry the topic title when the endpoint is a topic and are
// empty otherwise. Stale reports that at least one evidence turn derives from
// a superseded transcript revision: the review verdict (Status) is history and
// never changes, but a stale link is not usable for current retrieval or
// navigation. It is computed at read time from the stored evidence.
type MemoryLink struct {
	ID              string
	FromKind        string
	FromID          string
	FromTitle       string
	ToKind          string
	ToID            string
	ToTitle         string
	Relation        string
	Reason          string
	EvidenceTurnIDs []string
	Confidence      float64
	Status          string
	Model           string
	CreatedAt       time.Time
	Stale           bool
}

// LinkFilter narrows ListLinks. Zero values match every link.
type LinkFilter struct {
	Status  string // proposed, confirmed or rejected; empty means every status
	TopicID string // links with this topic on either endpoint
	Limit   int    // 0 means no limit
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// ValidateTopicLinks checks each proposal against the topic-link rules: the
// kind must be "topic_link", both topics must exist and differ, the relation
// must be one of the known values, the reason must be non-empty and at most
// 500 runes, at least one evidence turn must be present and every evidence
// turn must exist, and the confidence must lie in [0, 1]. Every proposal is
// returned in input order with its status; a rejected proposal keeps its
// original fields and gains a RejectionReason. The error is only non-nil for a
// database failure.
func ValidateTopicLinks(ctx context.Context, db queryer, proposals []LinkProposal) ([]ValidatedLink, error) {
	// Collect the ids that need to exist so existence is resolved with one
	// query per table instead of one query per proposal.
	topicIDs := make([]string, 0, len(proposals)*2)
	turnIDs := make([]string, 0, len(proposals))
	for _, p := range proposals {
		if p.FromTopicID != "" {
			topicIDs = append(topicIDs, p.FromTopicID)
		}
		if p.ToTopicID != "" {
			topicIDs = append(topicIDs, p.ToTopicID)
		}
		// A proposal over the evidence cap is rejected below before its ids are
		// ever looked up; skipping the collection here keeps one oversized
		// proposal from inflating the existence-query work past the caps.
		if len(p.EvidenceTurnIDs) > maxEvidenceTurnsPerProposal {
			continue
		}
		for _, id := range p.EvidenceTurnIDs {
			if id != "" {
				turnIDs = append(turnIDs, id)
			}
		}
	}
	topics, err := existingIDs(ctx, db, "topics", topicIDs)
	if err != nil {
		return nil, err
	}
	turns, currentTurns, err := turnExistence(ctx, db, turnIDs)
	if err != nil {
		return nil, err
	}

	out := make([]ValidatedLink, 0, len(proposals))
	for _, p := range proposals {
		link := ValidatedLink{LinkProposal: p}
		switch reason := rejectionReason(p, topics, turns, currentTurns); {
		case reason != "":
			link.Status = LinkStatusRejected
			link.RejectionReason = reason
		default:
			link.Status = LinkStatusValidated
		}
		out = append(out, link)
	}
	return out, nil
}

// rejectionReason returns the first rule a proposal violates, or "" when the
// proposal is valid. New proposals must cite turns of the current transcript
// revision: a superseded turn can support an audit record but never a new
// current relation.
func rejectionReason(p LinkProposal, topics, turns, currentTurns map[string]bool) string {
	if p.Kind != "topic_link" {
		return fmt.Sprintf("kind must be topic_link, got %q", p.Kind)
	}
	if !topics[p.FromTopicID] {
		return fmt.Sprintf("from topic %q not found", p.FromTopicID)
	}
	if !topics[p.ToTopicID] {
		return fmt.Sprintf("to topic %q not found", p.ToTopicID)
	}
	if p.FromTopicID == p.ToTopicID {
		return "from and to topic must differ"
	}
	if !topicLinkRelations[p.Relation] {
		return fmt.Sprintf("invalid relation %q", p.Relation)
	}
	if strings.TrimSpace(p.Reason) == "" {
		return "reason is empty"
	}
	if utf8.RuneCountInString(strings.TrimSpace(p.Reason)) > maxLinkReasonRunes {
		return fmt.Sprintf("reason exceeds %d characters", maxLinkReasonRunes)
	}
	if len(p.EvidenceTurnIDs) == 0 {
		return "evidence must contain at least one turn"
	}
	if len(p.EvidenceTurnIDs) > maxEvidenceTurnsPerProposal {
		return fmt.Sprintf("evidence must contain at most %d turns", maxEvidenceTurnsPerProposal)
	}
	for _, id := range p.EvidenceTurnIDs {
		if !turns[id] {
			return fmt.Sprintf("evidence turn %q not found", id)
		}
		if !currentTurns[id] {
			return fmt.Sprintf("evidence turn %q is not from the current transcript revision", id)
		}
	}
	if math.IsNaN(p.Confidence) || p.Confidence < 0 || p.Confidence > 1 {
		return fmt.Sprintf("confidence %v out of range [0,1]", p.Confidence)
	}
	return ""
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// existingIDs returns the subset of ids present in the given table. The table
// name is a package-internal constant, never caller input.
func existingIDs(ctx context.Context, db queryer, table string, ids []string) (map[string]bool, error) {
	found := map[string]bool{}
	if len(ids) == 0 {
		return found, nil
	}
	unique := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return found, nil
	}
	for start := 0; start < len(unique); start += idQueryChunk {
		end := min(start+idQueryChunk, len(unique))
		chunk := unique[start:end]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := db.QueryContext(ctx, "SELECT id FROM "+table+" WHERE id IN ("+placeholders(len(chunk))+")", args...)
		if err != nil {
			return nil, fmt.Errorf("pipeline: check %s existence: %w", table, err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("pipeline: check %s existence: scan: %w", table, err)
			}
			found[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("pipeline: check %s existence: read: %w", table, err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("pipeline: check %s existence: read: %w", table, err)
		}
	}
	return found, nil
}

// turnExistence resolves which turn ids exist and which of those belong to
// the current transcript revision (legacy turns without attachment rows are
// current). A superseded turn exists but is not current.
func turnExistence(ctx context.Context, db queryer, ids []string) (map[string]bool, map[string]bool, error) {
	existing := map[string]bool{}
	current := map[string]bool{}
	unique := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return existing, current, nil
	}
	query := `SELECT id, ` + memory.CurrentTurnPredicate("turns") + ` FROM turns WHERE id IN (`
	for start := 0; start < len(unique); start += idQueryChunk {
		end := min(start+idQueryChunk, len(unique))
		chunk := unique[start:end]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := db.QueryContext(ctx, query+placeholders(len(chunk))+")", args...)
		if err != nil {
			return nil, nil, fmt.Errorf("pipeline: check turn currency: read: %w", err)
		}
		for rows.Next() {
			var id string
			var isCurrent int
			if err := rows.Scan(&id, &isCurrent); err != nil {
				rows.Close()
				return nil, nil, err
			}
			existing[id] = true
			if isCurrent == 1 {
				current[id] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("pipeline: check turn currency: read: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, nil, fmt.Errorf("pipeline: check turn currency: read: %w", err)
		}
	}
	return existing, current, nil
}

// rawLinkID derives the order-sensitive id of a memory link from its endpoint
// and relation tuple as given. Legacy rows written before symmetric relations
// were canonicalised keep such ids.
func rawLinkID(fromKind, fromID, toKind, toID, relation string) string {
	sum := sha256.Sum256([]byte(strings.Join(
		[]string{fromKind, fromID, toKind, toID, relation}, "|")))
	return "link:" + hex.EncodeToString(sum[:])[:32]
}

// linkID derives the deterministic id of a memory link from its endpoint and
// relation tuple. Symmetric relations canonicalise the endpoint order first,
// so the same relation is one row whichever way a proposal names its
// endpoints; the same tuple always yields the same id, which is what makes
// InsertLinks idempotent.
func linkID(fromKind, fromID, toKind, toID, relation string) string {
	fromID, toID = canonicalLinkEndpoints(relation, fromID, toID)
	return rawLinkID(fromKind, fromID, toKind, toID, relation)
}

// LinkOutcome describes what InsertLinks did with one accepted proposal. It is
// reported for every accepted proposal so that re-proposing an existing
// (from, to, relation) tuple is never silent.
type LinkOutcome string

const (
	// LinkInserted means a new row was stored with status proposed.
	LinkInserted LinkOutcome = "inserted"
	// LinkRefreshed means an existing proposed row kept its status and took the
	// new reason, evidence and confidence.
	LinkRefreshed LinkOutcome = "refreshed"
	// LinkRejectionHeld means the row was already rejected and keeps that
	// verdict: a later proposal, however it is phrased, is not new evidence.
	// Only an explicit human reopen returns the row to proposed.
	LinkRejectionHeld LinkOutcome = "rejection-held"
	// LinkUnchanged means the stored row already carries exactly this proposal.
	LinkUnchanged LinkOutcome = "unchanged"
	// LinkConfirmed means the row was already confirmed and is left untouched;
	// a confirmation is never overwritten by a later proposal.
	LinkConfirmed LinkOutcome = "confirmed"
)

// InsertedLink is the outcome of storing one accepted proposal, in input order.
type InsertedLink struct {
	ID      string
	Outcome LinkOutcome
}

// InsertLinks stores accepted topic-link proposals and reports the outcome of
// each. Rejected proposals and links whose kind is not topic_link are skipped:
// rejected evidence is never recorded, and only topic endpoints are written.
// A proposal's id is derived from (from, to, relation) with the endpoints of
// a symmetric relation in canonical (ascending id) order, so re-proposing a
// tuple never creates a second row and never reports success silently:
//
//   - no row yet: store as proposed (inserted);
//   - existing proposed row with new content: replace reason, evidence and
//     confidence, keeping the status and created_at (refreshed);
//   - existing proposed row with identical content: leave it alone
//     (unchanged);
//   - existing rejected row: leave it alone (rejection-held). A reviewer's
//     verdict is sticky; a later agent pass, however it rephrases the reason,
//     is not new evidence, so only an explicit review reopen clears it;
//   - existing confirmed row: leave it alone (confirmed).
//
// The model column keeps the first proposer: it attributes who first recorded
// the tuple. All writes happen in a single transaction.
func InsertLinks(ctx context.Context, db *sql.DB, model string, links []ValidatedLink, now time.Time) ([]InsertedLink, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("pipeline: insert links: begin: %w", err)
	}
	defer tx.Rollback()
	out, err := InsertLinksTx(ctx, tx, model, links, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("pipeline: insert links: commit: %w", err)
	}
	return out, nil
}

// InsertLinksTx applies the same proposal writes within the caller's transaction.
func InsertLinksTx(ctx context.Context, tx *sql.Tx, model string, links []ValidatedLink, now time.Time) ([]InsertedLink, error) {
	out := make([]InsertedLink, 0, len(links))
	for _, l := range links {
		if l.Kind != "topic_link" || l.Status != LinkStatusValidated {
			continue
		}
		if l.EvidenceTurnIDs == nil {
			l.EvidenceTurnIDs = []string{}
		}
		evidenceJSON, err := json.Marshal(l.EvidenceTurnIDs)
		if err != nil {
			return nil, fmt.Errorf("pipeline: insert links: marshal evidence: %w", err)
		}
		fromID, toID := canonicalLinkEndpoints(l.Relation, l.FromTopicID, l.ToTopicID)
		id := linkID("topic", fromID, "topic", toID, l.Relation)

		var (
			storedStatus, storedReason, storedEvidence string
			storedConfidence                           float64
		)
		err = tx.QueryRowContext(ctx,
			`SELECT status, reason, evidence_turn_ids_json, confidence FROM memory_links WHERE id = ?`, id).
			Scan(&storedStatus, &storedReason, &storedEvidence, &storedConfidence)
		if errors.Is(err, sql.ErrNoRows) && symmetricLinkRelations[l.Relation] {
			// A legacy row written before symmetric relations were
			// canonicalised keeps the reversed raw id (endpoints in
			// descending order). Fold it onto the canonical identity on
			// first touch, whichever order the proposal names, before the
			// normal status logic applies.
			legacyID := rawLinkID("topic", toID, "topic", fromID, l.Relation)
			err = tx.QueryRowContext(ctx,
				`SELECT status, reason, evidence_turn_ids_json, confidence FROM memory_links WHERE id = ?`, legacyID).
				Scan(&storedStatus, &storedReason, &storedEvidence, &storedConfidence)
			if err == nil {
				if _, err := tx.ExecContext(ctx,
					`UPDATE memory_links SET id=?, from_id=?, to_id=? WHERE id=?`, id, fromID, toID, legacyID,
				); err != nil {
					return nil, fmt.Errorf("pipeline: insert links: canonicalise %s: %w", legacyID, err)
				}
			}
		}
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO memory_links(id, from_kind, from_id, to_kind, to_id, relation, reason, evidence_turn_ids_json, confidence, status, model, created_at)
				 VALUES(?, 'topic', ?, 'topic', ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, fromID, toID, l.Relation, l.Reason,
				string(evidenceJSON), l.Confidence, LinkStatusProposed, model, now.UnixMilli(),
			); err != nil {
				return nil, fmt.Errorf("pipeline: insert links: %w", err)
			}
			out = append(out, InsertedLink{ID: id, Outcome: LinkInserted})
		case err != nil:
			return nil, fmt.Errorf("pipeline: insert links: read %s: %w", id, err)
		case storedStatus == LinkStatusConfirmed:
			out = append(out, InsertedLink{ID: id, Outcome: LinkConfirmed})
		case storedStatus == LinkStatusRejected:
			out = append(out, InsertedLink{ID: id, Outcome: LinkRejectionHeld})
		case storedReason == l.Reason && storedEvidence == string(evidenceJSON) && storedConfidence == l.Confidence:
			out = append(out, InsertedLink{ID: id, Outcome: LinkUnchanged})
		case storedStatus == LinkStatusProposed:
			if _, err := tx.ExecContext(ctx,
				`UPDATE memory_links SET reason = ?, evidence_turn_ids_json = ?, confidence = ? WHERE id = ?`,
				l.Reason, string(evidenceJSON), l.Confidence, id,
			); err != nil {
				return nil, fmt.Errorf("pipeline: insert links: update %s: %w", id, err)
			}
			out = append(out, InsertedLink{ID: id, Outcome: LinkRefreshed})
		default:
			return nil, fmt.Errorf("pipeline: insert links: unexpected status %q on %s", storedStatus, id)
		}
	}

	return out, nil
}

// ListLinks loads memory links in deterministic order (created_at, then id).
// The filter narrows the result by status, by one topic endpoint and by row
// limit; topic endpoint titles are resolved for readable review output.
func ListLinks(ctx context.Context, db *sql.DB, filter LinkFilter) ([]MemoryLink, error) {
	query := `SELECT l.id, l.from_kind, l.from_id, l.to_kind, l.to_id, l.relation, l.reason,
	                 l.evidence_turn_ids_json, l.confidence, l.status, l.model, l.created_at,
	                 COALESCE(tf.title, ''), COALESCE(tt.title, ''),
	                 EXISTS(SELECT 1 FROM json_each(l.evidence_turn_ids_json) je
	                        JOIN attachment_turns at ON at.turn_id=je.value
	                        JOIN source_attachments a ON a.id=at.attachment_id
	                        WHERE a.active=0)
	          FROM memory_links l
	          LEFT JOIN topics tf ON l.from_kind = 'topic' AND tf.id = l.from_id
	          LEFT JOIN topics tt ON l.to_kind = 'topic' AND tt.id = l.to_id`
	conditions := []string{}
	args := []any{}
	if filter.Status != "" {
		conditions = append(conditions, `l.status = ?`)
		args = append(args, filter.Status)
	}
	if filter.TopicID != "" {
		conditions = append(conditions, `(l.from_id = ? OR l.to_id = ?)`)
		args = append(args, filter.TopicID, filter.TopicID)
	}
	if len(conditions) > 0 {
		query += ` WHERE ` + strings.Join(conditions, ` AND `)
	}
	query += ` ORDER BY l.created_at, l.id`
	if filter.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, filter.Limit)
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("pipeline: list links: %w", err)
	}
	defer rows.Close()

	var out []MemoryLink
	for rows.Next() {
		var (
			l              MemoryLink
			evidenceJSON   string
			createdAtMilli int64
			isStale        int
		)
		if err := rows.Scan(&l.ID, &l.FromKind, &l.FromID, &l.ToKind, &l.ToID,
			&l.Relation, &l.Reason, &evidenceJSON, &l.Confidence, &l.Status, &l.Model,
			&createdAtMilli, &l.FromTitle, &l.ToTitle, &isStale); err != nil {
			return nil, fmt.Errorf("pipeline: list links: scan: %w", err)
		}
		l.Stale = isStale == 1
		l.CreatedAt = time.UnixMilli(createdAtMilli)
		if err := json.Unmarshal([]byte(evidenceJSON), &l.EvidenceTurnIDs); err != nil {
			return nil, fmt.Errorf("pipeline: list links %s: unmarshal evidence: %w", l.ID, err)
		}
		if l.EvidenceTurnIDs == nil {
			l.EvidenceTurnIDs = []string{}
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pipeline: list links: read: %w", err)
	}
	return out, nil
}

// ReviewLink transitions one memory link to the status implied by action.
// ReviewConfirm moves a proposed link to confirmed; ReviewReject moves a
// proposed or confirmed link to rejected; ReviewReopen returns a confirmed or
// rejected link to proposed so a mistaken verdict can be reconsidered.
// Repeating an action whose target status already holds is a no-op that
// returns the stored row, so replays are safe; any other transition fails with
// an error naming the current status. Rows are never deleted, so rejected
// links stay auditable.
func ReviewLink(ctx context.Context, db *sql.DB, id, action string) (MemoryLink, error) {
	if strings.TrimSpace(id) == "" {
		return MemoryLink{}, fmt.Errorf("pipeline: review link: link id is required")
	}
	link, err := getLink(ctx, db, id)
	if err != nil {
		return MemoryLink{}, err
	}
	var target string
	switch action {
	case ReviewConfirm:
		switch link.Status {
		case LinkStatusProposed:
			target = LinkStatusConfirmed
		case LinkStatusConfirmed:
			return link, nil
		default:
			return MemoryLink{}, fmt.Errorf("pipeline: cannot confirm link %s: status is %q", id, link.Status)
		}
	case ReviewReject:
		switch link.Status {
		case LinkStatusProposed, LinkStatusConfirmed:
			target = LinkStatusRejected
		default:
			return link, nil
		}
	case ReviewReopen:
		switch link.Status {
		case LinkStatusConfirmed, LinkStatusRejected:
			target = LinkStatusProposed
		default:
			return link, nil
		}
	default:
		return MemoryLink{}, fmt.Errorf("pipeline: unknown review action %q: want %q, %q or %q", action, ReviewConfirm, ReviewReject, ReviewReopen)
	}
	if _, err := db.ExecContext(ctx, `UPDATE memory_links SET status = ? WHERE id = ?`, target, id); err != nil {
		return MemoryLink{}, fmt.Errorf("pipeline: review link %s: %w", id, err)
	}
	link.Status = target
	return link, nil
}

// getLink loads one memory link by id, including resolved topic titles.
func getLink(ctx context.Context, db *sql.DB, id string) (MemoryLink, error) {
	row := db.QueryRowContext(ctx, `SELECT l.id, l.from_kind, l.from_id, l.to_kind, l.to_id, l.relation, l.reason,
	                 l.evidence_turn_ids_json, l.confidence, l.status, l.model, l.created_at,
	                 COALESCE(tf.title, ''), COALESCE(tt.title, '')
	          FROM memory_links l
	          LEFT JOIN topics tf ON l.from_kind = 'topic' AND tf.id = l.from_id
	          LEFT JOIN topics tt ON l.to_kind = 'topic' AND tt.id = l.to_id
	          WHERE l.id = ?`, id)
	var (
		l              MemoryLink
		evidenceJSON   string
		createdAtMilli int64
	)
	if err := row.Scan(&l.ID, &l.FromKind, &l.FromID, &l.ToKind, &l.ToID, &l.Relation, &l.Reason,
		&evidenceJSON, &l.Confidence, &l.Status, &l.Model, &createdAtMilli, &l.FromTitle, &l.ToTitle); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MemoryLink{}, fmt.Errorf("pipeline: link %q not found", id)
		}
		return MemoryLink{}, fmt.Errorf("pipeline: read link %s: %w", id, err)
	}
	l.CreatedAt = time.UnixMilli(createdAtMilli)
	if err := json.Unmarshal([]byte(evidenceJSON), &l.EvidenceTurnIDs); err != nil {
		return MemoryLink{}, fmt.Errorf("pipeline: read link %s: unmarshal evidence: %w", id, err)
	}
	if l.EvidenceTurnIDs == nil {
		l.EvidenceTurnIDs = []string{}
	}
	return l, nil
}
