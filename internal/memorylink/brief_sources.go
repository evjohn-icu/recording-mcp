package memorylink

import (
	"context"
	"database/sql"
	"encoding/json"
)

// Typed reads feeding the context brief projection: the only reads of
// memory_links outside this package. They run on the caller's read
// transaction, keep the stored rows in deterministic id order, and surface
// errors to the caller, which owns the legacy no-such-table fallback. An
// empty turn id list matches nothing. Stored JSON stays encoded; the caller
// decodes it at its original point in the projection flow.

// BriefContradictionHint is one stored contradiction link row surfaced as a
// brief conflict hint.
type BriefContradictionHint struct {
	ID                  string
	Reason              string
	EvidenceTurnIDsJSON string
	Status              string
}

// BriefContradictionHints returns non-rejected contradiction links whose
// evidence cites at least one of turnIDs, ordered by id. Rejected rows stay
// excluded because a dismissed hint must not re-enter projection.
func BriefContradictionHints(ctx context.Context, tx *sql.Tx, turnIDs []string) ([]BriefContradictionHint, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,reason,evidence_turn_ids_json,status FROM memory_links WHERE relation='contradiction' AND status<>'rejected' AND EXISTS(SELECT 1 FROM json_each(memory_links.evidence_turn_ids_json) j WHERE j.value IN (`+briefInClause(len(turnIDs))+`)) ORDER BY id`, briefArgs(turnIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BriefContradictionHint
	for rows.Next() {
		var h BriefContradictionHint
		if err := rows.Scan(&h.ID, &h.Reason, &h.EvidenceTurnIDsJSON, &h.Status); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// BriefLinkSource identifies one stored link citing one of the brief's
// selected turns for the source manifest, whatever its status; the caller
// keeps only links whose entry survived projection. EvidenceTurnIDsJSON and
// Confidence stay raw because the manifest hashes exactly those bytes.
type BriefLinkSource struct {
	ID                  string
	Status              string
	Reason              string
	EvidenceTurnIDsJSON string
	Confidence          float64
}

// BriefLinkSources returns links citing at least one of turnIDs, ordered by
// id.
func BriefLinkSources(ctx context.Context, tx *sql.Tx, turnIDs []string) ([]BriefLinkSource, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,status,reason,evidence_turn_ids_json,confidence FROM memory_links WHERE EXISTS(SELECT 1 FROM json_each(memory_links.evidence_turn_ids_json) e WHERE e.value IN (`+briefInClause(len(turnIDs))+`)) ORDER BY id`, briefArgs(turnIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BriefLinkSource
	for rows.Next() {
		var l BriefLinkSource
		if err := rows.Scan(&l.ID, &l.Status, &l.Reason, &l.EvidenceTurnIDsJSON, &l.Confidence); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ParseEvidenceTurnIDs decodes a link's stored evidence turn list. Kept next
// to the row type so the stored format has one decoding surface.
func ParseEvidenceTurnIDs(raw string) ([]string, error) {
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, err
	}
	return ids, nil
}

// briefInClause renders an IN (...) selector for the brief reads; an empty
// turn id list binds no arguments and matches nothing.
func briefInClause(n int) string {
	if n == 0 {
		return "NULL"
	}
	return placeholders(n)
}

// briefArgs binds turn ids positionally for the brief reads.
func briefArgs(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}
