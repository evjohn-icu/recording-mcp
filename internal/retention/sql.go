// Shared row-list helpers for the retention persistence owners. They mirror
// the memory package's helpers so the owners never import memory; every
// helper is package-private.
package retention

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// tablePurgeError wraps an unconditional retirement-purge failure with the
// offending table, matching the historical coordinator error message.
func tablePurgeError(table string, err error) error {
	return fmt.Errorf("purge retired profile table %s: %w", table, err)
}

// DigestQuery is one labeled entry of the forget preview state hash. The
// label and the streamed result rows feed the hash; each caller re-runs the
// SQL against its own transaction or connection.
type DigestQuery struct {
	Label string
	SQL   string
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// idsFromQuery scans one string column of ordered rows.
func idsFromQuery(ctx context.Context, q queryer, sqlText string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func placeholders(ids []string) string {
	return strings.TrimRight(strings.Repeat("?,", len(ids)), ",")
}

// placeholdersOrFalse keeps empty selections a valid, always-false predicate
// instead of malformed SQL.
func placeholdersOrFalse(ids []string) string {
	if len(ids) == 0 {
		return "FALSE"
	}
	return placeholders(ids)
}

func stringsToAny(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}
