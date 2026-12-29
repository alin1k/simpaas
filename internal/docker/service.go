package docker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const (
	labelService = "simpaas.service"
	labelSpec    = "simpaas.spec"
)

// ServiceSpec describes a container simpaas itself depends on, such as Caddy.
type ServiceSpec struct {
	Name     string
	Image    string
	Command  []string
	Port     int            // the port it listens on
	PublicAt netip.AddrPort // where that port is reachable on this machine
	Folders  []Folder
}

// Folder gives a service read-only access to a folder on this machine.
type Folder struct {
	Host      string
	Container string
}

// EnsureService makes sure the service is running exactly as described, and
// returns its container name. If the description changed, such as after a simpaas
// update, the container is replaced.
func (d *Docker) EnsureService(ctx context.Context, spec ServiceSpec) (string, error) {
	name := d.instance + "-" + spec.Name
	if err := d.ensureService(ctx, name, spec); err != nil {
		return "", fmt.Errorf("run %s: %w", spec.Name, err)
	}
	return name, nil
}

func (d *Docker) ensureService(ctx context.Context, name string, spec ServiceSpec) error {
	encoded, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(encoded)
	hash := hex.EncodeToString(sum[:])

	existing, err := d.api.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	exists := err == nil
	if exists && existing.Container.Config.Labels[labelInstance] != d.instance {
		return fmt.Errorf("a container named %s already exists and isn't managed by simpaas", name)
	}
	if exists && existing.Container.Config.Labels[labelSpec] == hash {
		return d.Start(ctx, name) // does nothing if it's already running
	}

	// Download before removing the old container, to keep the gap short.
	if err := d.PullIfMissing(ctx, spec.Image); err != nil {
		return err
	}
	if exists {
		if err := d.Stop(ctx, name); err != nil {
			return err
		}
		if err := d.Remove(ctx, name); err != nil {
			return err
		}
	}

	port, ok := network.PortFrom(uint16(spec.Port), network.TCP)
	if !ok {
		return fmt.Errorf("invalid port %d", spec.Port)
	}
	var binds []string
	for _, f := range spec.Folders {
		binds = append(binds, f.Host+":"+f.Container+":ro")
	}
	_, err = d.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image:        spec.Image,
			Cmd:          spec.Command,
			ExposedPorts: network.PortSet{port: {}},
			Labels: map[string]string{
				labelInstance: d.instance,
				labelService:  spec.Name,
				labelSpec:     hash,
			},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: container.NetworkMode(d.instance),
			PortBindings: network.PortMap{port: {{
				HostIP:   spec.PublicAt.Addr(),
				HostPort: fmt.Sprint(spec.PublicAt.Port()),
			}}},
			Binds:         binds,
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			LogConfig:     logLimits,
		},
	})
	if err != nil {
		return err
	}
	return d.Start(ctx, name)
}

// PullIfMissing skips the download when the image is already here, so simpaas
// can start without internet access.
func (d *Docker) PullIfMissing(ctx context.Context, image string) error {
	_, err := d.api.ImageInspect(ctx, image)
	if errdefs.IsNotFound(err) {
		_, err = d.Pull(ctx, image)
	}
	return err
}

// Exec runs a command inside a service's container, giving it input to read. The
// error includes what the command printed.
func (d *Docker) Exec(ctx context.Context, name string, input []byte, command ...string) error {
	created, err := d.api.ExecCreate(ctx, name, client.ExecCreateOptions{
		Cmd: command, AttachStdin: true, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return fmt.Errorf("run %s in %s: %w", command[0], name, err)
	}
	attached, err := d.api.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return fmt.Errorf("run %s in %s: %w", command[0], name, err)
	}
	defer attached.Close()
	// Reading and writing ignore ctx, so close the connection when it ends.
	defer context.AfterFunc(ctx, attached.Close)()

	// If this fails, the command stopped early, and its output says why.
	attached.Conn.Write(input)
	attached.CloseWrite()

	var output bytes.Buffer
	if _, err := stdcopy.StdCopy(&output, &output, attached.Reader); err != nil {
		return fmt.Errorf("run %s in %s: %w", command[0], name, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := d.api.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
	if err != nil {
		return fmt.Errorf("run %s in %s: %w", command[0], name, err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("%s in %s failed: %s", command[0], name, strings.TrimSpace(output.String()))
	}
	return nil
}
