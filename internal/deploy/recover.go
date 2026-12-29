package deploy

import (
	"context"
	"errors"
	"fmt"
	"log"

	"simpaas/internal/docker"
	"simpaas/internal/store"
)

// recoverApps makes the containers and static files match the database after a crash, a reboot or
// an ordinary restart. Apps that are already right are left alone. A problem
// with one app is reported without holding up the others.
func (e *Engine) recoverApps(ctx context.Context) error {
	apps, err := e.store.Apps()
	if err != nil {
		return err
	}
	containers, err := e.docker.List(ctx)
	if err != nil {
		return err
	}
	byApp := map[string][]docker.Container{}
	for _, c := range containers {
		byApp[c.App] = append(byApp[c.App], c)
	}

	for _, app := range apps {
		var err error
		if app.Type == "static" {
			err = e.recoverSite(ctx, app)
		} else {
			err = e.recoverContainer(ctx, app, byApp[app.Name])
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			log.Printf("could not restore %s: %v", app.Name, err)
			e.note(app.ID, app.ActiveDeployID, "error", "Could not restore the app: "+err.Error())
		}
		delete(byApp, app.Name)
	}
	for name := range byApp {
		log.Printf("leaving the containers of %q alone, because this data folder has no such app", name)
	}
	return nil
}

// recoverContainer removes whatever an interrupted deploy left behind, then
// makes sure the active version is running.
func (e *Engine) recoverContainer(ctx context.Context, app store.App, containers []docker.Container) error {
	var active *docker.Container
	for _, c := range containers {
		if c.DeployID == app.ActiveDeployID {
			active = &c
			continue
		}
		// The wrong data folder must not cost anyone a running app.
		_, known, err := e.store.Digest(app.ID, c.DeployID)
		if err != nil {
			return err
		}
		if !known {
			log.Printf("leaving container %s alone, because this data folder has no such deploy", c.Name)
			continue
		}
		if err := e.docker.Stop(ctx, c.ID); err != nil {
			return err
		}
		e.discard(ctx, app, c.ID, c.DeployID)
		log.Printf("removed the unfinished or replaced version %d of %s", c.DeployID, app.Name)
	}
	if app.ActiveDeployID == 0 {
		return nil // nothing has been released yet
	}

	var id string
	var running bool
	if active != nil {
		id, running = active.ID, active.Running
	} else {
		var err error
		if id, err = e.recreateActive(ctx, app); err != nil {
			return err
		}
	}
	if !running {
		if err := e.docker.Start(ctx, id); err != nil {
			return err
		}
		log.Printf("started version %d of %s", app.ActiveDeployID, app.Name)
		e.note(app.ID, app.ActiveDeployID, "info", "Started again by startup recovery")
	}
	// The deploy may have been interrupted just before this.
	return e.docker.EnableRestart(ctx, id)
}

// recreateActive builds the active version's container again from its exact
// image, for example after Docker's data was cleared.
func (e *Engine) recreateActive(ctx context.Context, app store.App) (string, error) {
	image, _, err := e.store.Digest(app.ID, app.ActiveDeployID)
	if err != nil {
		return "", err
	}
	if image == "" {
		return "", errors.New("its container is missing and its exact image is unknown")
	}
	if err := e.docker.PullIfMissing(ctx, image); err != nil {
		return "", fmt.Errorf("its container is missing: %w", err)
	}
	return e.docker.Create(ctx, docker.Spec{
		App: app.Name, DeployID: app.ActiveDeployID, Image: image, Port: app.Port,
	})
}
