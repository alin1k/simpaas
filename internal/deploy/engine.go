// Package deploy releases new versions of apps.
package deploy

import (
	"context"
	"errors"
	"fmt"

	"simpaas/internal/caddy"
	"simpaas/internal/docker"
	"simpaas/internal/store"
)

type Engine struct {
	store  *store.Store
	docker *docker.Docker
	caddy  *caddy.Caddy
}

func NewEngine(s *store.Store, d *docker.Docker, c *caddy.Caddy) *Engine {
	return &Engine{store: s, docker: d, caddy: c}
}

// Start brings Caddy up, serving the versions the database marks active.
func (e *Engine) Start(ctx context.Context) error {
	routes, err := e.routes()
	if err != nil {
		return err
	}
	return e.caddy.Start(ctx, routes)
}

// Run is a placeholder until the deploy flow exists.
func (e *Engine) Run(ctx context.Context, job *store.Job) error {
	return errors.New("deploying is not built yet")
}

// routes turns the addresses in the database into places Caddy can reach.
func (e *Engine) routes() ([]caddy.Route, error) {
	saved, err := e.store.Routes()
	if err != nil {
		return nil, err
	}
	var routes []caddy.Route
	for _, r := range saved {
		route := caddy.Route{Hostname: r.Hostname, Path: r.Path}
		switch {
		case r.ActiveDeployID == 0:
			// Nothing to serve yet.
		case r.AppType == "static":
			route.Folder = fmt.Sprintf("%s/%d", r.AppName, r.ActiveDeployID)
		default:
			route.Upstream = fmt.Sprintf("%s:%d", e.docker.ContainerName(r.AppName, r.ActiveDeployID), r.Port)
		}
		routes = append(routes, route)
	}
	return routes, nil
}
