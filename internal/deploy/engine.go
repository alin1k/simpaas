// Package deploy releases new versions of apps.
package deploy

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"sync"

	"simpaas/internal/caddy"
	"simpaas/internal/docker"
	"simpaas/internal/store"
)

type Engine struct {
	store  *store.Store
	docker *docker.Docker
	caddy  *caddy.Caddy
	// routing is held while changing what visitors see, so that adding a route
	// can't undo the switch of a deploy that is about to be marked active.
	routing sync.Mutex
	// logsDir keeps the logs of containers that have been removed.
	logsDir string
	// sitesDir holds the files of static apps, as <app>/<deploy>.
	sitesDir string
	// onStep lets tests interrupt a deploy between its steps.
	onStep func(name string)
}

func NewEngine(s *store.Store, d *docker.Docker, c *caddy.Caddy, dataDir string) *Engine {
	return &Engine{
		store:    s,
		docker:   d,
		caddy:    c,
		logsDir:  filepath.Join(dataDir, "logs"),
		sitesDir: filepath.Join(dataDir, "sites"),
		onStep:   func(string) {},
	}
}

// Start puts every app back to the version the database marks active, then
// brings Caddy up to serve them. Call it before running any deploys.
func (e *Engine) Start(ctx context.Context) error {
	if err := e.recoverApps(ctx); err != nil {
		return err
	}
	routes, err := e.routes(nil)
	if err != nil {
		return err
	}
	if err := e.caddy.Start(ctx, routes); err != nil {
		return err
	}
	return e.cleanSites()
}

// Run carries out one deploy. An error means the new version isn't live.
func (e *Engine) Run(ctx context.Context, job *store.Job) error {
	app, err := e.store.App(job.AppID)
	if err != nil {
		return err
	}
	if app.Type == "static" {
		return e.deployStatic(ctx, job, app)
	}
	return e.deployContainer(ctx, job, app)
}

// goLive sends visitors to a new version and marks it active.
func (e *Engine) goLive(ctx context.Context, app store.App, deployID int64) error {
	e.routing.Lock()
	defer e.routing.Unlock()
	routes, err := e.routes(map[string]int64{app.Name: deployID})
	if err != nil {
		return err
	}
	if err := e.caddy.Apply(ctx, routes); err != nil {
		return err
	}
	e.onStep("visitors switched")
	return e.store.Activate(app.ID, deployID)
}

// ApplyRoutes sends visitors to the versions the database marks active. Call it
// after changing routes.
func (e *Engine) ApplyRoutes(ctx context.Context) error {
	e.routing.Lock()
	defer e.routing.Unlock()
	routes, err := e.routes(nil)
	if err != nil {
		return err
	}
	return e.caddy.Apply(ctx, routes)
}

// Running returns the IDs of the deploys whose containers are running.
func (e *Engine) Running(ctx context.Context) (map[int64]bool, error) {
	containers, err := e.docker.List(ctx)
	if err != nil {
		return nil, err
	}
	running := map[int64]bool{}
	for _, c := range containers {
		if c.Running {
			running[c.DeployID] = true
		}
	}
	return running, nil
}

// note adds to the event log. Failing to write it shouldn't fail a deploy.
func (e *Engine) note(appID, deployID int64, level, message string) {
	if err := e.store.AddEvent(appID, deployID, level, message); err != nil {
		log.Printf("could not save event %q: %v", message, err)
	}
}

func (e *Engine) logPath(app string, deployID int64) string {
	return filepath.Join(e.logsDir, app, fmt.Sprintf("%d.log", deployID))
}

// routes turns the addresses in the database into places Caddy can reach. Each
// app gets its active version, unless versions names another deploy for it.
func (e *Engine) routes(versions map[string]int64) ([]caddy.Route, error) {
	saved, err := e.store.Routes()
	if err != nil {
		return nil, err
	}
	var routes []caddy.Route
	for _, r := range saved {
		if version, ok := versions[r.AppName]; ok {
			r.ActiveDeployID = version
		}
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
