package memory

import "context"

func (s *Store) Health(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// ConversationTitles retains requested IDs whose conversation is missing.
func (s *Store) ConversationTitles(ctx context.Context, ids []string) (map[string]string, error) {
	titles := make(map[string]string, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, seen := titles[id]; seen || id == "" {
			continue
		}
		titles[id] = ""
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return titles, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,title FROM conversations WHERE id IN (`+placeholders(unique)+`)`, stringsToAny(unique)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		titles[id] = title
	}
	return titles, rows.Err()
}
