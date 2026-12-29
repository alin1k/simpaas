package store

import (
	"database/sql"
	"errors"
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

// AddApp saves a new app. ID and ActiveDeployID are ignored.
func (s *Store) AddApp(a App) error {
	if err := checkApp(a); err != nil {
		return err
	}
	err := s.inTx(func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM apps WHERE name = ?)`, a.Name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return invalid("there is already an app called %s", a.Name)
		}
		// Static apps leave the container settings empty.
		_, err := tx.Exec(`INSERT INTO apps (name, type, port, health_path, health_timeout_seconds)
			VALUES (?, ?, nullif(?, 0), nullif(?, ''), nullif(?, 0))`,
			a.Name, a.Type, a.Port, a.HealthPath, int64(a.HealthTimeout/time.Second))
		return err
	})
	if err != nil {
		return fmt.Errorf("add app: %w", err)
	}
	return nil
}

const selectApps = `
	SELECT id, name, type, coalesce(active_deploy_id, 0), coalesce(port, 0),
		coalesce(health_path, ''), coalesce(health_timeout_seconds, 0)
	FROM apps`

func scanApp(scan func(...any) error) (App, error) {
	var a App
	var seconds int64
	err := scan(&a.ID, &a.Name, &a.Type, &a.ActiveDeployID, &a.Port, &a.HealthPath, &seconds)
	a.HealthTimeout = time.Duration(seconds) * time.Second
	return a, err
}

func (s *Store) App(id int64) (App, error) {
	a, err := scanApp(s.db.QueryRow(selectApps+` WHERE id = ?`, id).Scan)
	if err != nil {
		return App{}, fmt.Errorf("read app %d: %w", id, err)
	}
	return a, nil
}

func (s *Store) Apps() ([]App, error) {
	rows, err := s.db.Query(selectApps + ` ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("read apps: %w", err)
	}
	defer rows.Close()
	var apps []App
	for rows.Next() {
		a, err := scanApp(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("read apps: %w", err)
		}
		apps = append(apps, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read apps: %w", err)
	}
	return apps, nil
}

// Digest returns the exact image one of an app's deploys used, which is empty if
// it never got that far. The bool is false if the app has no such deploy.
func (s *Store) Digest(appID, deployID int64) (string, bool, error) {
	var digest string
	err := s.db.QueryRow(`SELECT coalesce(digest, '') FROM deploys WHERE app_id = ? AND id = ?`,
		appID, deployID).Scan(&digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read deploy %d: %w", deployID, err)
	}
	return digest, true, nil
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

// AddEvent records something for people to read. Level is info or error, and
// deployID is 0 if it isn't about a deploy.
func (s *Store) AddEvent(appID, deployID int64, level, message string) error {
	return s.inTx(func(tx *sql.Tx) error { return addEvent(tx, appID, deployID, level, message) })
}
