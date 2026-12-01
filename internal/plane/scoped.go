package plane

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Scoped borrows the event store with scope enforced before ingestion validation
// and state projection. Closing this view leaves the owning service open.
func (s *Service) Scoped(scope string) *Service {
	return New(&scopedRepository{source: s.repo, scope: strings.TrimSpace(scope)})
}

type scopedRepository struct {
	source Repository
	scope  string
}

func (r *scopedRepository) Close() error { return nil }
func (r *scopedRepository) Events(ctx context.Context) ([]Event, error) {
	if r.scope == "" {
		return nil, errors.New("event scope required")
	}
	if sqlRepo, ok := r.source.(*sqliteRepository); ok {
		rows, err := sqlRepo.db.QueryContext(ctx, `SELECT payload FROM events WHERE json_extract(payload,'$.structured_data.scope')=? ORDER BY id`, r.scope)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []Event{}
		for rows.Next() {
			var raw string
			var e Event
			if err := rows.Scan(&raw); err != nil {
				return nil, err
			}
			if err := json.Unmarshal([]byte(raw), &e); err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, rows.Err()
	}
	events, err := r.source.Events(ctx)
	if err != nil {
		return nil, err
	}
	out := []Event{}
	for _, e := range events {
		if str(e.StructuredData, "scope") == r.scope {
			out = append(out, e)
		}
	}
	return out, nil
}
func (r *scopedRepository) Append(ctx context.Context, events []Event) (int, error) {
	if r.scope == "" {
		return 0, errors.New("event scope required")
	}
	out := make([]Event, len(events))
	for i, e := range events {
		if scope, exists := e.StructuredData["scope"]; exists && scope != r.scope {
			return 0, errors.New("event scope does not match profile")
		}
		data := make(map[string]any, len(e.StructuredData)+1)
		for k, v := range e.StructuredData {
			data[k] = v
		}
		data["scope"] = r.scope
		e.StructuredData = data
		out[i] = e
	}
	return r.source.Append(ctx, out)
}
