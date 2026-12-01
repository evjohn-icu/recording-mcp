package memory

import "context"

// EventRetentionBarriers includes completed and pending operations: neither may
// allow a historical external copy to become visible during migration.
type EventRetentionBarriers struct {
	Retired         bool
	Conversations   []string
	SuppressedNotes []string
}

func (s *Store) EventRetentionBarriers(ctx context.Context) (EventRetentionBarriers, error) {
	var result EventRetentionBarriers
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM profile_control WHERE id=1 AND retired=1)`).Scan(&result.Retired)
	if err != nil {
		return result, err
	}
	result.Conversations, err = idsFromQuery(ctx, s.db, `SELECT DISTINCT conversation_id FROM forget_tombstones WHERE conversation_id<>'' ORDER BY conversation_id`)
	if err != nil {
		return result, err
	}
	result.SuppressedNotes, err = idsFromQuery(ctx, s.db, `SELECT DISTINCT note_id FROM suppression_cleanup_operations ORDER BY note_id`)
	return result, err
}
