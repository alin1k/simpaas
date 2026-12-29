package deploy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"simpaas/internal/docker"
	"simpaas/internal/store"
)

const healthInterval = 250 * time.Millisecond

var healthClient = &http.Client{
	Timeout:   5 * time.Second,
	Transport: &http.Transport{DisableKeepAlives: true},
	// A redirect, such as to HTTPS, already shows that the app is answering.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// waitHealthy returns once the app answers its health path with a success or a
// redirect. It gives up when the app's health timeout passes, or at once if the
// container exits.
func (e *Engine) waitHealthy(ctx context.Context, id string, app store.App) error {
	timeout, cancel := context.WithTimeout(ctx, app.HealthTimeout)
	defer cancel()

	last := errors.New("no answer")
	for {
		c, err := e.docker.Inspect(ctx, id)
		if err != nil {
			return err
		}
		if !c.Running {
			return exitError(c)
		}
		err = checkHealth(timeout, "http://"+c.Address+app.HealthPath)
		if err == nil {
			return nil
		}
		if timeout.Err() == nil {
			last = err // otherwise it only says that time ran out
		}
		select {
		case <-timeout.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("not healthy after %s: %w", app.HealthTimeout, last)
		case <-time.After(healthInterval):
		}
	}
}

func checkHealth(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := healthClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 399 {
		return fmt.Errorf("the health check answered %s", resp.Status)
	}
	return nil
}

func exitError(c docker.Container) error {
	if c.OOMKilled {
		return errors.New("the app ran out of memory and was stopped")
	}
	return fmt.Errorf("the app exited with code %d", c.ExitCode)
}
