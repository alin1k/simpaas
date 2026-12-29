// Package caddy runs Caddy, which receives all visitors, and tells it where to
// send them.
package caddy

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"simpaas/internal/docker"
)

const (
	image             = "caddy:2.11.9-alpine"
	configInContainer = "/etc/simpaas"
	sitesInContainer  = "/srv/sites"

	// Caddy starts from currentFile, so it comes back with the last working
	// config after a crash or reboot, even if simpaas isn't running.
	currentFile = "caddy.json"
	nextFile    = "caddy.next.json"
)

type Caddy struct {
	docker    *docker.Docker
	configDir string
	sitesDir  string
	listen    netip.AddrPort
	container string
	mu        sync.Mutex // one config change at a time
}

// New prepares Caddy to receive visitors at the listen address. Static sites are
// served from the sites folder inside dataDir.
func New(d *docker.Docker, dataDir string, listen netip.AddrPort) (*Caddy, error) {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	return &Caddy{
		docker:    d,
		configDir: filepath.Join(dataDir, "caddy"),
		sitesDir:  filepath.Join(dataDir, "sites"),
		listen:    listen,
	}, nil
}

// Start makes sure Caddy is running with the given routes. If it already is, it
// keeps serving throughout.
func (c *Caddy) Start(ctx context.Context, routes []Route) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	config, err := buildConfig(routes)
	if err != nil {
		return fmt.Errorf("build Caddy config: %w", err)
	}
	for _, dir := range []string{c.configDir, c.sitesDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("prepare Caddy folders: %w", err)
		}
	}
	// A new container needs a config to start from. An existing one is only
	// replaced once Caddy has accepted the new one.
	current := filepath.Join(c.configDir, currentFile)
	if _, err := os.Stat(current); os.IsNotExist(err) {
		if err := writeConfig(current, config); err != nil {
			return err
		}
	}

	name, err := c.docker.EnsureService(ctx, docker.ServiceSpec{
		Name:     "caddy",
		Image:    image,
		Command:  []string{"caddy", "run", "--config", configInContainer + "/" + currentFile},
		Port:     80,
		PublicAt: c.listen,
		Folders: []docker.Folder{
			{Host: c.configDir, Container: configInContainer},
			{Host: c.sitesDir, Container: sitesInContainer},
		},
	})
	if err != nil {
		return err
	}
	c.container = name

	// A container that just started needs a moment before it accepts changes.
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := c.load(ctx, config)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Apply switches to the given routes without dropping requests. If it fails,
// Caddy keeps its previous routes. Call Start first.
func (c *Caddy) Apply(ctx context.Context, routes []Route) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	config, err := buildConfig(routes)
	if err != nil {
		return fmt.Errorf("build Caddy config: %w", err)
	}
	return c.load(ctx, config)
}

func (c *Caddy) load(ctx context.Context, config []byte) error {
	// Caddy's admin API only listens inside its own container, so apps can't
	// use it to change where visitors go. The config is sent directly, because
	// Docker Desktop can show a container an old copy of a file that just
	// changed, and Caddy would then report success without changing anything.
	err := c.docker.Exec(ctx, c.container, config, "caddy", "reload", "--config", "-")
	if err != nil {
		return fmt.Errorf("update Caddy routes: %w", err)
	}
	next := filepath.Join(c.configDir, nextFile)
	if err := writeConfig(next, config); err != nil {
		return err
	}
	if err := os.Rename(next, filepath.Join(c.configDir, currentFile)); err != nil {
		return fmt.Errorf("save Caddy config: %w", err)
	}
	return nil
}

func writeConfig(path string, config []byte) error {
	if err := os.WriteFile(path, config, 0o600); err != nil {
		return fmt.Errorf("write Caddy config: %w", err)
	}
	return nil
}
