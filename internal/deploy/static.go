package deploy

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"simpaas/internal/store"
)

const (
	// siteFolder is where a static app's image keeps its built files.
	siteFolder = "/site"
	// unfinished marks a folder that is still being filled.
	unfinished = ".tmp"
)

// deployStatic puts a new version of a static app live. Each version has its own
// folder and Caddy switches between them, so there is no downtime, and until the
// switch nothing about the live version changes.
//
// As with containers, a cancelled ctx stops the deploy where it is and leaves
// the rest to startup recovery.
func (e *Engine) deployStatic(ctx context.Context, job *store.Job, app store.App) error {
	image, err := e.prepareSite(ctx, app, job.DeployID, job.Image)
	if err != nil {
		return err
	}
	if err := e.store.SetDigest(job.DeployID, image); err != nil {
		return errors.Join(err, os.RemoveAll(e.sitePath(app.Name, job.DeployID)))
	}
	e.note(app.ID, job.DeployID, "info", "Files are ready")
	e.onStep("files ready")

	if err := e.switchSite(ctx, job, app); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return e.restoreSite(ctx, job, app, err)
	}
	e.onStep("new version active")

	// The new version is live. Problems from here on are only worth a note.
	if err := e.removeOldSites(app.Name, job.DeployID); err != nil {
		e.note(app.ID, job.DeployID, "error", "Could not remove old files: "+err.Error())
	}
	e.onStep("old version removed")
	return nil
}

func (e *Engine) switchSite(ctx context.Context, job *store.Job, app store.App) error {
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

// restoreSite sends visitors back to the old version, then removes the new one.
func (e *Engine) restoreSite(ctx context.Context, job *store.Job, app store.App, reason error) error {
	routes, err := e.routes(nil)
	if err == nil {
		err = e.caddy.Apply(ctx, routes)
	}
	if err != nil {
		// Caddy may still be using the new files, so keep them.
		return fmt.Errorf("%w; could not go back to the old version: %w", reason, err)
	}
	if err := os.RemoveAll(e.sitePath(app.Name, job.DeployID)); err != nil {
		e.note(app.ID, job.DeployID, "error", "Could not remove the failed version: "+err.Error())
	}
	return reason
}

// prepareSite downloads a version's files into its folder and returns the pinned
// image. The folder only gets its final name once it's complete, so a folder
// with that name can always be served.
func (e *Engine) prepareSite(ctx context.Context, app store.App, deployID int64, image string) (string, error) {
	final := e.sitePath(app.Name, deployID)
	temporary := final + unfinished
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return "", err
	}
	if err := os.RemoveAll(temporary); err != nil {
		return "", err
	}
	pinned, err := e.docker.PullFiles(ctx, image, siteFolder, temporary)
	if err == nil {
		e.onStep("files copied")
		err = checkSite(temporary)
	}
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(temporary))
	}
	// Get the files safely on disk before relying on them, so a power cut can't
	// leave the live version with empty files.
	syscall.Sync()
	if err := os.Rename(temporary, final); err != nil {
		return "", errors.Join(err, os.RemoveAll(temporary))
	}
	return pinned, nil
}

func checkSite(folder string) error {
	info, err := os.Stat(filepath.Join(folder, "index.html"))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the image has no index.html in %s", siteFolder)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("index.html in %s is not a file", siteFolder)
	}
	return nil
}

// recoverSite downloads the active version again if its files are missing.
func (e *Engine) recoverSite(ctx context.Context, app store.App) error {
	if app.ActiveDeployID == 0 {
		return nil // nothing has been released yet
	}
	_, err := os.Stat(e.sitePath(app.Name, app.ActiveDeployID))
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	image, _, err := e.store.Digest(app.ID, app.ActiveDeployID)
	if err != nil {
		return err
	}
	if image == "" {
		return errors.New("its files are missing and its exact image is unknown")
	}
	if _, err := e.prepareSite(ctx, app, app.ActiveDeployID, image); err != nil {
		return fmt.Errorf("its files are missing: %w", err)
	}
	log.Printf("downloaded the files of version %d of %s again", app.ActiveDeployID, app.Name)
	e.note(app.ID, app.ActiveDeployID, "info", "Files downloaded again by startup recovery")
	return nil
}

// cleanSites removes files that interrupted deploys left behind. Call it once
// Caddy has the right routes, because until then it may be serving them.
func (e *Engine) cleanSites() error {
	apps, err := e.store.Apps()
	if err != nil {
		return err
	}
	for _, app := range apps {
		if app.Type != "static" {
			continue
		}
		if err := e.removeOldSites(app.Name, app.ActiveDeployID); err != nil {
			log.Printf("could not remove old files of %s: %v", app.Name, err)
		}
	}
	return nil
}

// removeOldSites keeps the active version and the one before it, for rollback.
func (e *Engine) removeOldSites(app string, active int64) error {
	folder := filepath.Join(e.sitesDir, app)
	entries, err := os.ReadDir(folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var previous int64
	versions := map[string]int64{}
	for _, entry := range entries {
		id, err := strconv.ParseInt(strings.TrimSuffix(entry.Name(), unfinished), 10, 64)
		if err != nil {
			continue // not made by simpaas
		}
		versions[entry.Name()] = id
		if id < active && !strings.HasSuffix(entry.Name(), unfinished) {
			previous = max(previous, id)
		}
	}
	for name, id := range versions {
		if !strings.HasSuffix(name, unfinished) && (id == active || id == previous) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(folder, name)); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) sitePath(app string, deployID int64) string {
	return filepath.Join(e.sitesDir, app, strconv.FormatInt(deployID, 10))
}
