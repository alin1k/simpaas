// Package testdocker gives tests a private image registry and small app images,
// and removes everything they created in Docker afterwards.
package testdocker

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Port is what the test app listens on.
const Port = 8080

type Env struct {
	// Instance is a unique name to pass to docker.Connect.
	Instance string
	registry string // such as 127.0.0.1:25000
}

// New starts an empty registry. Tests using it are skipped by go test -short.
func New(t *testing.T) *Env {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	e := &Env{Instance: fmt.Sprintf("simpaas-test-%08x", rand.Uint32())}
	registryName := e.Instance + "-registry"
	t.Cleanup(func() { e.cleanUp(t, registryName) })
	// Host networking puts the registry on the loopback address of the machine
	// Docker runs on. With Docker Desktop that is a VM, which can't reach a port
	// published on the Mac's loopback.
	e.registry = fmt.Sprintf("127.0.0.1:%d", 20000+rand.IntN(10000))
	run(t, "docker", "run", "-d", "--name", registryName, "--network", "host",
		"-e", "REGISTRY_HTTP_ADDR="+e.registry, "registry:2")
	for range 100 {
		if strings.Contains(run(t, "docker", "logs", registryName), "listening on") {
			return e
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("registry did not start")
	return nil
}

// cleanUp removes only things carrying this test's unique name.
func (e *Env) cleanUp(t *testing.T, registryName string) {
	if ids := output(t, "docker", "ps", "-aq", "--filter", "label=simpaas.instance="+e.Instance); ids != "" {
		output(t, "docker", append([]string{"rm", "-fv"}, strings.Fields(ids)...)...)
	}
	if ids := output(t, "docker", "network", "ls", "-q", "--filter", "label=simpaas.instance="+e.Instance); ids != "" {
		output(t, "docker", append([]string{"network", "rm"}, strings.Fields(ids)...)...)
	}
	if e.registry != "" {
		if ids := output(t, "docker", "images", "-q", "--filter", "reference="+e.registry+"/*"); ids != "" {
			output(t, "docker", append([]string{"rmi", "-f"}, strings.Fields(ids)...)...)
		}
	}
	output(t, "docker", "rm", "-fv", registryName)
}

// Image builds the test app with the given behaviour, pushes it to the registry
// and removes the local copy, so that using it needs a real pull. An empty arch
// means this machine's.
//
// Builds normally attach provenance, which also lists the CPU type where Docker
// checks it before downloading. PlainImage leaves it out.
func (e *Env) Image(t *testing.T, mode, arch string) string {
	t.Helper()
	return e.image(t, mode, arch, true)
}

func (e *Env) PlainImage(t *testing.T, mode, arch string) string {
	t.Helper()
	return e.image(t, mode, arch, false)
}

func (e *Env) image(t *testing.T, mode, arch string, provenance bool) string {
	t.Helper()
	if arch == "" {
		arch = runtime.GOARCH
	}
	_, self, _, _ := runtime.Caller(0)
	dir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "app"), ".")
	build.Dir = filepath.Join(filepath.Dir(self), "app")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build test app: %v\n%s", err, out)
	}
	dockerfile := fmt.Sprintf("FROM scratch\nCOPY app /app\nCMD [\"/app\", %q]\n", mode)
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}
	return e.push(t, dir, fmt.Sprintf("app:%s-%s-%t", mode, arch, provenance), arch, provenance)
}

// Site builds an image holding only the given files, by path from the top of
// the image. A value starting with "-> " makes a symbolic link.
func (e *Env) Site(t *testing.T, tag, arch string, provenance bool, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, "files", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if target, isLink := strings.CutPrefix(content, "-> "); isLink {
			err = os.Symlink(target, path)
		} else {
			err = os.WriteFile(path, []byte(content), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\nCOPY files /\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return e.push(t, dir, "site:"+tag, arch, provenance)
}

func (e *Env) push(t *testing.T, dir, name, arch string, provenance bool) string {
	t.Helper()
	if arch == "" {
		arch = runtime.GOARCH
	}
	image := e.registry + "/" + name
	run(t, "docker", "build", "-q", "--platform", "linux/"+arch,
		fmt.Sprintf("--provenance=%t", provenance), "-t", image, dir)
	run(t, "docker", "push", "-q", image)
	run(t, "docker", "rmi", image)
	return image
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// output is like run, but lets cleanup continue after an error.
func output(t *testing.T, name string, args ...string) string {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		t.Errorf("clean up: %s %s: %v", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}
