package deploy

import (
	"context"
	"errors"
	"fmt"

	"simpaas/internal/docker"
	"simpaas/internal/store"
)

// deployContainer replaces an app's running container with a new version. Only
// one version runs at a time, so there is a short gap. If the new version
// doesn't work, the old one is started again.
//
// If ctx is cancelled, simpaas is shutting down. The deploy then stops where it
// is, and startup recovery puts things right, as it would after a crash.
func (e *Engine) deployContainer(ctx context.Context, job *store.Job, app store.App) error {
	// Everything that can fail early happens while the old version still runs.
	image, err := e.docker.Pull(ctx, job.Image)
	if err != nil {
		return err
	}
	if err := e.store.SetDigest(job.DeployID, image); err != nil {
		return err
	}
	e.note(app.ID, job.DeployID, "info", "Image downloaded")
	e.onStep("image downloaded")
	newID, err := e.docker.Create(ctx, docker.Spec{
		App: app.Name, DeployID: job.DeployID, Image: image, Port: app.Port,
	})
	if err != nil {
		return err
	}
	e.onStep("new container created")
	others, err := e.otherContainers(ctx, app, newID)
	if err != nil {
		return errors.Join(err, e.docker.Remove(ctx, newID))
	}

	if err := e.switchTo(ctx, job, app, newID, others); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return e.restoreOld(ctx, job, app, newID, others, err)
	}

	// The new version is live. Problems from here on are only worth a note.
	e.onStep("new version active")
	if err := e.docker.EnableRestart(ctx, newID); err != nil {
		e.note(app.ID, job.DeployID, "error", err.Error())
	}
	for _, c := range others {
		e.discard(ctx, app, c.ID, c.DeployID)
	}
	e.onStep("old version removed")
	return nil
}

// switchTo stops the old version, starts the new one and sends visitors to it.
func (e *Engine) switchTo(ctx context.Context, job *store.Job, app store.App, newID string, others []docker.Container) error {
	for _, c := range others {
		if err := e.docker.Stop(ctx, c.ID); err != nil {
			return err
		}
	}
	e.onStep("old version stopped")
	if err := e.docker.Start(ctx, newID); err != nil {
		return err
	}
	e.onStep("new version started")
	if err := e.waitHealthy(ctx, newID, app); err != nil {
		return err
	}
	e.note(app.ID, job.DeployID, "info", "New version is healthy")
	e.onStep("new version healthy")

	routes, err := e.routes(map[string]int64{app.Name: job.DeployID})
	if err != nil {
		return err
	}
	if err := e.caddy.Apply(ctx, routes); err != nil {
		return err
	}
	e.onStep("visitors switched")
	return e.store.Activate(app.ID, job.DeployID)
}

// restoreOld removes a new version that failed and brings the old one back. It
// returns the reason for the failure, plus anything that went wrong here.
func (e *Engine) restoreOld(ctx context.Context, job *store.Job, app store.App, newID string, others []docker.Container, reason error) error {
	e.note(app.ID, job.DeployID, "error", "New version failed: "+reason.Error())
	if err := e.docker.Stop(ctx, newID); err != nil {
		// Starting the old version now could leave two running.
		return fmt.Errorf("%w; the old version was not restarted, because the new one can't be stopped: %w", reason, err)
	}
	e.discard(ctx, app, newID, job.DeployID)
	e.onStep("failed version removed")

	if app.ActiveDeployID == 0 {
		return reason // this was the first deploy
	}
	if err := e.startOld(ctx, app, others); err != nil {
		return fmt.Errorf("%w; the old version is also down: %w", reason, err)
	}
	e.note(app.ID, job.DeployID, "info", fmt.Sprintf("Went back to deploy %d", app.ActiveDeployID))
	return reason
}

func (e *Engine) startOld(ctx context.Context, app store.App, others []docker.Container) error {
	for _, c := range others {
		if c.DeployID != app.ActiveDeployID {
			continue
		}
		if err := e.docker.Start(ctx, c.ID); err != nil {
			return err
		}
		// Usually Caddy never left the old version, and this changes nothing.
		routes, err := e.routes(nil)
		if err != nil {
			return err
		}
		if err := e.caddy.Apply(ctx, routes); err != nil {
			return err
		}
		return e.waitHealthy(ctx, c.ID, app)
	}
	return fmt.Errorf("the container for deploy %d is missing", app.ActiveDeployID)
}

// discard saves a stopped container's logs and removes it. If the logs can't be
// saved, it keeps the container.
func (e *Engine) discard(ctx context.Context, app store.App, id string, deployID int64) {
	err := e.docker.SaveLogs(ctx, id, e.logPath(app.Name, deployID))
	if err == nil {
		err = e.docker.Remove(ctx, id)
	}
	if err != nil {
		e.note(app.ID, deployID, "error", fmt.Sprintf("Could not clean up deploy %d: %v", deployID, err))
	}
}

// otherContainers returns the app's containers except the given one. Normally
// that's just the active version.
func (e *Engine) otherContainers(ctx context.Context, app store.App, id string) ([]docker.Container, error) {
	all, err := e.docker.List(ctx)
	if err != nil {
		return nil, err
	}
	var others []docker.Container
	for _, c := range all {
		if c.App == app.Name && c.ID != id {
			others = append(others, c)
		}
	}
	return others, nil
}
