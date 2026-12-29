package store

import (
	"database/sql"
	"fmt"
	"time"
)

type App struct {
	ID   int64
	Name string
	Type string // container or static
	// ActiveDeployID is the version that should be serving, or 0 for none yet.
	ActiveDeployID int64

	// Container apps only.
	Port          int
	HealthPath    string
	HealthTimeout time.Duration
}

func (s *Store) App(id int64) (App, error) {
	a := App{ID: id}
	var seconds int64
	err := s.db.QueryRow(`
		SELECT name, type, coalesce(active_deploy_id, 0), coalesce(port, 0),
			coalesce(health_path, ''), coalesce(health_timeout_seconds, 0)
		FROM apps WHERE id = ?`, id,
	).Scan(&a.Name, &a.Type, &a.ActiveDeployID, &a.Port, &a.HealthPath, &seconds)
	if err != nil {
		return App{}, fmt.Errorf("read app %d: %w", id, err)
	}
	a.HealthTimeout = time.Duration(seconds) * time.Second
	return a, nil
}

// SetDigest records the exact image a deploy uses.
func (s *Store) SetDigest(deployID int64, digest string) error {
	if _, err := s.db.Exec(`UPDATE deploys SET digest = ? WHERE id = ?`, digest, deployID); err != nil {
		return fmt.Errorf("save image digest: %w", err)
	}
	return nil
}

// Activate makes a deploy the version its app should be serving.
func (s *Store) Activate(appID, deployID int64) error {
	if _, err := s.db.Exec(`UPDATE apps SET active_deploy_id = ? WHERE id = ?`, deployID, appID); err != nil {
		return fmt.Errorf("mark deploy %d active: %w", deployID, err)
	}
	return nil
}

// AddEvent records something for people to read. Level is info or error.
func (s *Store) AddEvent(appID, deployID int64, level, message string) error {
	return s.inTx(func(tx *sql.Tx) error { return addEvent(tx, appID, deployID, level, message) })
}
