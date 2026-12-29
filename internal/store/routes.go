package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// Route is an address and the app that answers it.
type Route struct {
	Hostname string
	Path     string
	AppName  string
	AppType  string // container or static
	Port     int    // container apps only
	// ActiveDeployID is the version to serve, or 0 if there is none yet.
	ActiveDeployID int64
}

// AddRoute makes an app answer at a hostname and path, and returns the route's
// ID. An empty path means everything.
func (s *Store) AddRoute(app, host, path string) (int64, error) {
	host, path, err := cleanRoute(host, path)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.inTx(func(tx *sql.Tx) error {
		var appID int64
		err := tx.QueryRow(`SELECT id FROM apps WHERE name = ?`, app).Scan(&appID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAppNotFound
		}
		if err != nil {
			return err
		}
		var owner string
		err = tx.QueryRow(`SELECT apps.name FROM routes JOIN apps ON apps.id = routes.app_id
			WHERE hostname = ? AND path = ?`, host, path).Scan(&owner)
		if err == nil {
			return invalid("%s%s already belongs to %s", host, path, owner)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return tx.QueryRow(`INSERT INTO routes (app_id, hostname, path) VALUES (?, ?, ?) RETURNING id`,
			appID, host, path).Scan(&id)
	})
	if err != nil {
		return 0, fmt.Errorf("add route: %w", err)
	}
	return id, nil
}

func (s *Store) DeleteRoute(id int64) error {
	if _, err := s.db.Exec(`DELETE FROM routes WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete route: %w", err)
	}
	return nil
}

func (s *Store) Routes() ([]Route, error) {
	rows, err := s.db.Query(`
		SELECT routes.hostname, routes.path, apps.name, apps.type,
			coalesce(apps.port, 0), coalesce(apps.active_deploy_id, 0)
		FROM routes JOIN apps ON apps.id = routes.app_id
		ORDER BY routes.id`)
	if err != nil {
		return nil, fmt.Errorf("read routes: %w", err)
	}
	defer rows.Close()
	var routes []Route
	for rows.Next() {
		var r Route
		if err := rows.Scan(&r.Hostname, &r.Path, &r.AppName, &r.AppType, &r.Port, &r.ActiveDeployID); err != nil {
			return nil, fmt.Errorf("read routes: %w", err)
		}
		routes = append(routes, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read routes: %w", err)
	}
	return routes, nil
}
