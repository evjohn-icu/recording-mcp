package app

import (
	"context"
	"errors"
	"strings"

	"recordingmcp/internal/plane"
)

// RetainedLegacyEvents applies durable retention decisions before a first
// sidecar import. Source and destination writers must be stopped for cutover.
func (s *Service) RetainedLegacyEvents(ctx context.Context, events []plane.Event) ([]plane.Event, error) {
	barriers, err := s.Store.EventRetentionBarriers(ctx)
	if err != nil {
		return nil, err
	}
	if barriers.Retired {
		return nil, errors.New("legacy event source is permanently retired")
	}
	conversations := make(map[string]bool, len(barriers.Conversations))
	for _, id := range barriers.Conversations {
		conversations[id] = true
	}
	suppressed := make(map[string]bool, len(barriers.SuppressedNotes))
	for _, id := range barriers.SuppressedNotes {
		suppressed[id] = true
	}
	excluded, err := s.forgetEventIDs(ctx, events, conversations, suppressed)
	if err != nil {
		return nil, err
	}
	out := make([]plane.Event, 0, len(events))
	for _, event := range events {
		if !excluded[event.ID] {
			out = append(out, event)
		}
	}
	return out, nil
}

func (s *Service) forgetEventIDs(ctx context.Context, events []plane.Event, conversations, suppressed map[string]bool) (map[string]bool, error) {
	chosen := map[string]bool{}
	for _, e := range events {
		// Suppression names the exact note. Independent user facts citing the same
		// transcript are preserved; suppression does not imply source forgetting.
		if len(suppressed) > 0 {
			switch ids := e.StructuredData["source_note_ids"].(type) {
			case []string:
				for _, id := range ids {
					if suppressed[id] {
						chosen[e.ID] = true
					}
				}
			case []any:
				for _, id := range ids {
					if value, ok := id.(string); ok && suppressed[value] {
						chosen[e.ID] = true
					}
				}
			}
		}
		if len(conversations) == 0 {
			continue
		}
		matches := e.ConversationID != "" && conversations[e.ConversationID]
		refs, malformed := sourceReferences(e)
		if !matches && (len(refs) == 0 || malformed) {
			continue
		}
		if len(refs) == 0 || malformed {
			if matches {
				chosen[e.ID] = true
			}
			continue
		}
		for _, ref := range refs {
			at := strings.LastIndex(ref, "@")
			if at <= 0 {
				chosen[e.ID] = true
				break
			}
			exists, err := s.Store.RetainsTurn(ctx, ref[:at])
			if err != nil {
				return nil, err
			}
			if !exists {
				chosen[e.ID] = true
				break
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, e := range events {
			for _, key := range []string{"target_event_id", "target_id"} {
				target, _ := e.StructuredData[key].(string)
				if !chosen[e.ID] && target != "" && chosen[target] {
					chosen[e.ID] = true
					changed = true
				}
			}
		}
	}
	return chosen, nil
}
