package store

import "fmt"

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
