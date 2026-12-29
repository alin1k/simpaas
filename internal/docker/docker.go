// Package docker is the only place simpaas talks to Docker. Access to Docker is
// effectively root on the server, so it exposes just the operations a deploy
// needs, and only for containers simpaas created itself.
package docker

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"

	"github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	labelInstance = "simpaas.instance"
	labelApp      = "simpaas.app"
	labelDeploy   = "simpaas.deploy"
)

// logLimits caps logs at about 10 MB per container.
var logLimits = container.LogConfig{
	Type:   "json-file",
	Config: map[string]string{"max-size": "5m", "max-file": "2"},
}

type Docker struct {
	api      *client.Client
	instance string
	arch     string
}

// Connect checks that Docker is running and creates the network that Caddy and
// the apps share. The instance name goes into the name and labels of everything
// created, so tests and a real simpaas can use the same Docker.
func Connect(ctx context.Context, instance string) (*Docker, error) {
	opts := []client.Opt{client.FromEnv}
	if host := desktopHost(); host != "" {
		opts = append(opts, client.WithHost(host))
	}
	api, err := client.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("set up Docker client: %w", err)
	}
	version, err := api.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		api.Close()
		return nil, fmt.Errorf("connect to Docker (is it running?): %w", err)
	}
	d := &Docker{api: api, instance: instance, arch: version.Arch}
	if err := d.ensureNetwork(ctx); err != nil {
		api.Close()
		return nil, err
	}
	return d, nil
}

func (d *Docker) Close() error { return d.api.Close() }

// desktopHost returns Docker Desktop's per-user socket on a Mac where the
// standard one doesn't exist. Empty means the client's default is right.
func desktopHost() string {
	if os.Getenv("DOCKER_HOST") != "" {
		return ""
	}
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	socket := filepath.Join(home, ".docker", "run", "docker.sock")
	if _, err := os.Stat(socket); err != nil {
		return ""
	}
	return "unix://" + socket
}

func (d *Docker) ensureNetwork(ctx context.Context) error {
	_, err := d.api.NetworkInspect(ctx, d.instance, client.NetworkInspectOptions{})
	if errdefs.IsNotFound(err) {
		_, err = d.api.NetworkCreate(ctx, d.instance, client.NetworkCreateOptions{
			Driver: "bridge",
			Labels: map[string]string{labelInstance: d.instance},
		})
	}
	if err != nil {
		return fmt.Errorf("prepare Docker network %s: %w", d.instance, err)
	}
	return nil
}

// Pull downloads an image that will be run as a container, and checks that it
// was built for this server's CPU. It returns the image pinned to its exact
// digest, such as ghcr.io/me/app@sha256:..., so a tag that moves later can't
// change what runs.
func (d *Docker) Pull(ctx context.Context, image string) (pinned string, err error) {
	pulled, err := d.pull(ctx, image, nil)
	if err != nil {
		return "", err
	}
	if p := pulled.platform; p.OS != "linux" || p.Architecture != d.arch {
		return "", fmt.Errorf("%s is built for %s/%s, but this server needs linux/%s",
			image, p.OS, p.Architecture, d.arch)
	}
	return pulled.pinned, nil
}

type pulledImage struct {
	pinned   string
	platform ocispec.Platform
}

// pull downloads an image for the given platform. With nil, Docker prefers this
// server's, but may return another one if that's all there is.
func (d *Docker) pull(ctx context.Context, image string, platform *ocispec.Platform) (pulledImage, error) {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return pulledImage{}, fmt.Errorf("image name %q: %w", image, err)
	}
	// Without a tag, Docker would download every tag there is.
	named = reference.TagNameOnly(named)

	var pullOptions client.ImagePullOptions
	var inspectOptions []client.ImageInspectOption
	if platform != nil {
		pullOptions.Platforms = []ocispec.Platform{*platform}
		inspectOptions = append(inspectOptions, client.ImageInspectWithPlatform(platform))
	}
	progress, err := d.api.ImagePull(ctx, named.String(), pullOptions)
	if err != nil {
		return pulledImage{}, fmt.Errorf("pull %s: %w", image, err)
	}
	defer progress.Close()
	if err := progress.Wait(ctx); err != nil {
		return pulledImage{}, fmt.Errorf("pull %s: %w", image, err)
	}

	info, err := d.api.ImageInspect(ctx, named.String(), inspectOptions...)
	if err != nil {
		return pulledImage{}, fmt.Errorf("inspect %s: %w", image, err)
	}
	for _, repoDigest := range info.RepoDigests {
		candidate, err := reference.ParseNormalizedNamed(repoDigest)
		if err == nil && candidate.Name() == named.Name() {
			return pulledImage{
				pinned:   candidate.String(),
				platform: ocispec.Platform{OS: info.Os, Architecture: info.Architecture, Variant: info.Variant},
			}, nil
		}
	}
	return pulledImage{}, fmt.Errorf("Docker reported no digest for %s", image)
}

// Spec describes the container for one version of an app.
type Spec struct {
	App      string
	DeployID int64
	Image    string // pinned, as returned by Pull
	Port     int    // the port the app listens on
}

// ContainerName is the name of the container for one version of an app, which is
// also how Caddy reaches it on the shared network.
func (d *Docker) ContainerName(app string, deployID int64) string {
	return fmt.Sprintf("%s-%s-%d", d.instance, app, deployID)
}

// Create prepares a container without starting it and returns its ID. It won't
// restart by itself until EnableRestart is called.
func (d *Docker) Create(ctx context.Context, spec Spec) (string, error) {
	port, ok := network.PortFrom(uint16(spec.Port), network.TCP)
	if !ok || spec.Port < 1 || spec.Port > 65535 {
		return "", fmt.Errorf("invalid port %d", spec.Port)
	}
	created, err := d.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: d.ContainerName(spec.App, spec.DeployID),
		Config: &container.Config{
			Image:        spec.Image,
			ExposedPorts: network.PortSet{port: {}},
			Labels: map[string]string{
				labelInstance: d.instance,
				labelApp:      spec.App,
				labelDeploy:   strconv.FormatInt(spec.DeployID, 10),
			},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: container.NetworkMode(d.instance),
			// Any free port, reachable only from this machine, for health checks.
			// Visitors come through Caddy, over the shared network.
			PortBindings: network.PortMap{port: {{HostIP: netip.MustParseAddr("127.0.0.1")}}},
			LogConfig:    logLimits,
		},
	})
	if err != nil {
		return "", fmt.Errorf("create container for %s: %w", spec.App, err)
	}
	return created.ID, nil
}

func (d *Docker) Start(ctx context.Context, id string) error {
	if _, err := d.api.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	return nil
}

// Stop asks the app to exit and kills it if it hasn't after 10 seconds.
// Stopping a stopped container does nothing.
func (d *Docker) Stop(ctx context.Context, id string) error {
	if _, err := d.api.ContainerStop(ctx, id, client.ContainerStopOptions{}); err != nil {
		return fmt.Errorf("stop container: %w", err)
	}
	return nil
}

// EnableRestart makes Docker restart the container after a crash or a server
// reboot, but not after Stop.
func (d *Docker) EnableRestart(ctx context.Context, id string) error {
	_, err := d.api.ContainerUpdate(ctx, id, client.ContainerUpdateOptions{
		RestartPolicy: &container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
	})
	if err != nil {
		return fmt.Errorf("enable container restarts: %w", err)
	}
	return nil
}

// Remove deletes a stopped container and its logs. Docker refuses if the
// container is still running. Removing a missing container does nothing.
func (d *Docker) Remove(ctx context.Context, id string) error {
	_, err := d.api.ContainerRemove(ctx, id, client.ContainerRemoveOptions{})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove container: %w", err)
	}
	return nil
}

// SaveLogs writes everything the container has logged to a file.
func (d *Docker) SaveLogs(ctx context.Context, id, path string) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("save container logs: %w", err)
		}
	}()
	logs, err := d.api.ContainerLogs(ctx, id, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Timestamps: true,
	})
	if err != nil {
		return err
	}
	defer logs.Close()

	// Owner-only, because apps may log private data.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := stdcopy.StdCopy(file, file, logs)
	return errors.Join(copyErr, file.Close())
}

// Container is the current state of a container simpaas created.
type Container struct {
	ID        string
	Name      string
	App       string
	DeployID  int64
	Running   bool
	ExitCode  int
	OOMKilled bool // stopped for using too much memory
	// Address is where this machine can reach the app, such as
	// 127.0.0.1:49153. It changes each time the container starts and is empty
	// while it's stopped.
	Address string
}

func (d *Docker) Inspect(ctx context.Context, id string) (Container, error) {
	result, err := d.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return Container{}, fmt.Errorf("inspect container: %w", err)
	}
	info := result.Container
	deployID, err := strconv.ParseInt(info.Config.Labels[labelDeploy], 10, 64)
	if err != nil {
		return Container{}, fmt.Errorf("container %s has no valid deploy label", info.Name)
	}
	c := Container{
		ID:        info.ID,
		Name:      info.Name[1:], // Docker adds a leading slash
		App:       info.Config.Labels[labelApp],
		DeployID:  deployID,
		Running:   info.State.Running,
		ExitCode:  info.State.ExitCode,
		OOMKilled: info.State.OOMKilled,
	}
	for _, bindings := range info.NetworkSettings.Ports {
		for _, b := range bindings {
			c.Address = b.HostIP.String() + ":" + b.HostPort
		}
	}
	return c, nil
}

// List returns this instance's app containers, including stopped ones.
func (d *Docker) List(ctx context.Context) ([]Container, error) {
	found, err := d.api.ContainerList(ctx, client.ContainerListOptions{
		All: true,
		Filters: client.Filters{}.
			Add("label", labelInstance+"="+d.instance).
			Add("label", labelDeploy),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	var containers []Container
	for _, summary := range found.Items {
		c, err := d.Inspect(ctx, summary.ID)
		if err != nil {
			return nil, err
		}
		containers = append(containers, c)
	}
	return containers, nil
}
