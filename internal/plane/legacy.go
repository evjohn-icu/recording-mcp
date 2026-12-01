package plane

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
)

// OpenLegacy uses the Web sidecar and atomically merges the prototype events
// once. The durable marker prevents deleted legacy events being replayed later.
// All writers must be stopped when upgrading from the shared-file prototype.
func OpenLegacy(ctx context.Context, memoryPath string, retain func(context.Context, []Event) ([]Event, error)) (*Service, error) {
	if memoryPath == ":memory:" || memoryPath == "" {
		return Open(":memory:")
	}
	service, err := Open(memoryPath + ".events.db")
	if err != nil {
		return nil, err
	}
	if err := service.mergeLegacy(ctx, memoryPath, retain); err != nil {
		service.Close()
		return nil, err
	}
	return service, nil
}
func (s *Service) mergeLegacy(ctx context.Context, memoryPath string, retain func(context.Context, []Event) ([]Event, error)) error {
	repo := s.repo.(*sqliteRepository)
	tx, err := repo.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS legacy_event_migrations(id INTEGER PRIMARY KEY CHECK(id=1))`); err != nil {
		return err
	}
	var complete bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM legacy_event_migrations WHERE id=1)`).Scan(&complete); err != nil {
		return err
	}
	if complete {
		return nil
	}
	abs, err := filepath.Abs(memoryPath)
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro"}
	source, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer source.Close()
	var present bool
	if err = source.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='events')`).Scan(&present); err != nil {
		return err
	}
	if present {
		rows, err := source.QueryContext(ctx, `SELECT id,payload FROM events ORDER BY id`)
		if err != nil {
			return err
		}
		var events []Event
		for rows.Next() {
			var id, raw string
			if err = rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return err
			}
			var event Event
			if err = json.Unmarshal([]byte(raw), &event); err != nil {
				rows.Close()
				return fmt.Errorf("legacy event %s: invalid payload", id)
			}
			if event.ID != id {
				rows.Close()
				return fmt.Errorf("legacy event %s: identity mismatch", id)
			}
			events = append(events, event)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if retain != nil {
			events, err = retain(ctx, events)
			if err != nil {
				return err
			}
		}
		for _, event := range events {
			id := event.ID
			raw, err := json.Marshal(event)
			if err != nil {
				return err
			}
			var old string
			err = tx.QueryRowContext(ctx, `SELECT payload FROM events WHERE id=?`, id).Scan(&old)
			if err == nil {
				var prior Event
				if err = json.Unmarshal([]byte(old), &prior); err != nil {
					return err
				}
				if !reflect.DeepEqual(prior, event) {
					return fmt.Errorf("conflicting legacy event ID %q", id)
				}
				continue
			}
			if err != sql.ErrNoRows {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO events(id,payload) VALUES(?,?)`, id, string(raw)); err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_event_migrations(id) VALUES(1)`); err != nil {
		return err
	}
	return tx.Commit()
}
