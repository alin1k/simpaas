package docker

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// PullFiles downloads an image that only holds files, and copies one of its
// folders to dest, which must not exist yet. Nothing in the image is ever run,
// so it may be built for any CPU. It returns the pinned image, like Pull.
func (d *Docker) PullFiles(ctx context.Context, image, folder, dest string) (pinned string, err error) {
	pulled, err := d.pullAnyPlatform(ctx, image)
	if err != nil {
		return "", err
	}

	// Docker can only copy files out of a container, so make one and never
	// start it. The fixed name lets the next call remove one left by a crash.
	name := d.instance + "-files"
	if err := d.Remove(ctx, name); err != nil {
		return "", err
	}
	_, err = d.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:     name,
		Platform: &pulled.platform,
		Config: &container.Config{
			Image:  pulled.pinned,
			Cmd:    []string{"never-run"}, // required, even though it's unused
			Labels: map[string]string{labelInstance: d.instance},
		},
	})
	if err != nil {
		return "", fmt.Errorf("open %s: %w", image, err)
	}
	defer func() { err = errors.Join(err, d.Remove(context.WithoutCancel(ctx), name)) }()

	files, err := d.api.CopyFromContainer(ctx, name, client.CopyFromContainerOptions{SourcePath: folder})
	if errdefs.IsNotFound(err) {
		return "", fmt.Errorf("%s has no %s folder", image, folder)
	}
	if err != nil {
		return "", fmt.Errorf("copy files from %s: %w", image, err)
	}
	defer files.Content.Close()
	if !files.Stat.Mode.IsDir() {
		return "", fmt.Errorf("%s in %s is not a folder", folder, image)
	}
	if err := extract(files.Content, path.Base(folder), dest); err != nil {
		return "", fmt.Errorf("copy files from %s: %w", image, err)
	}
	return pulled.pinned, nil
}

// pullAnyPlatform tries the other CPU types if there's no image for this one.
func (d *Docker) pullAnyPlatform(ctx context.Context, image string) (pulledImage, error) {
	pulled, err := d.pull(ctx, image, nil)
	for _, arch := range []string{"amd64", "arm64"} {
		if err == nil || ctx.Err() != nil {
			break
		}
		if arch == d.arch {
			continue
		}
		other, otherErr := d.pull(ctx, image, &ocispec.Platform{OS: "linux", Architecture: arch})
		if otherErr == nil {
			return other, nil
		}
	}
	return pulled, err
}

// extract writes a tar archive of the folder called top into dest. The archive
// isn't trusted: only plain files and folders are accepted, and os.Root makes
// sure none of them can end up outside dest.
func extract(archive io.Reader, top, dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()

	reader := tar.NewReader(archive)
	for {
		entry, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(entry.Name, "/")
		if name == top {
			continue
		}
		name, ok := strings.CutPrefix(name, top+"/")
		if !ok || !filepath.IsLocal(name) {
			return fmt.Errorf("unexpected path %q", entry.Name)
		}
		switch entry.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o700)
		case tar.TypeReg:
			err = extractFile(root, name, reader)
		default:
			err = fmt.Errorf("%q is a link or special file, and only plain files are allowed", name)
		}
		if err != nil {
			return err
		}
	}
}

// extractFile leaves the file with the current time, not the archive's. Builds
// often give every file the same fixed time, and Caddy would then tell browsers
// that a changed file of the same size is still the one they have.
func extractFile(root *os.Root, name string, content io.Reader) error {
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, content)
	return errors.Join(copyErr, file.Close())
}
