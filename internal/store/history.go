package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Deploy is one attempt to release a version of an app.
type Deploy struct {
	ID     int64
	App    string
	Image  string // as requested
	Status string // queued, running, succeeded or failed
	Error  string
}

// Deploy returns one deploy. The bool is false if there's no such deploy.
func (s *Store) Deploy(id int64) (Deploy, bool, error) {
	d := Deploy{ID: id}
	err := s.db.QueryRow(`
		SELECT apps.name, deploys.image, deploys.status, coalesce(deploys.error, '')
		FROM deploys JOIN apps ON apps.id = deploys.app_id WHERE deploys.id = ?`, id,
	).Scan(&d.App, &d.Image, &d.Status, &d.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return Deploy{}, false, nil
	}
	if err != nil {
		return Deploy{}, false, fmt.Errorf("read deploy %d: %w", id, err)
	}
	return d, true, nil
}

type Event struct {
	ID       int64
	App      string // empty if it isn't about an app
	DeployID int64  // 0 if it isn't about a deploy
	Level    string // info or error
	Message  string
	Time     time.Time
}

// DeployEvents returns a deploy's events that came after the given event ID,
// oldest first.
func (s *Store) DeployEvents(deployID, after int64) ([]Event, error) {
	return s.events(`WHERE events.deploy_id = ? AND events.id > ? ORDER BY events.id`, deployID, after)
}

// RecentEvents returns the latest events, newest first.
func (s *Store) RecentEvents(limit int) ([]Event, error) {
	return s.events(`ORDER BY events.id DESC LIMIT ?`, limit)
}

func (s *Store) events(filter string, args ...any) ([]Event, error) {
	rows, err := s.db.Query(`
		SELECT events.id, coalesce(apps.name, ''), coalesce(events.deploy_id, 0),
			events.level, events.message, events.created_at
		FROM events LEFT JOIN apps ON apps.id = events.app_id `+filter, args...)
	if err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var e Event
		var seconds int64
		if err := rows.Scan(&e.ID, &e.App, &e.DeployID, &e.Level, &e.Message, &seconds); err != nil {
			return nil, fmt.Errorf("read events: %w", err)
		}
		e.Time = time.Unix(seconds, 0)
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	return events, nil
}
