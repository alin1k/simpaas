package docker

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"simpaas/internal/testdocker"
)

func TestDocker(t *testing.T) {
	env := testdocker.New(t)
	d, err := Connect(t.Context(), env.Instance)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	// The group makes the parallel tests finish before the registry is removed.
	t.Run("group", func(t *testing.T) {
		t.Run("lifecycle", func(t *testing.T) { t.Parallel(); testLifecycle(t, d, env) })
		t.Run("crash", func(t *testing.T) { t.Parallel(); testCrash(t, d, env) })
		t.Run("bad pulls", func(t *testing.T) { t.Parallel(); testBadPulls(t, d, env) })
		t.Run("files", func(t *testing.T) { t.Parallel(); testPullFiles(t, d, env) })
	})
}

func testLifecycle(t *testing.T, d *Docker, env *testdocker.Env) {
	ctx := t.Context()
	image, err := d.Pull(ctx, env.Image(t, "good", ""))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(image, "/app@sha256:") {
		t.Errorf("image is not pinned: %s", image)
	}

	id, err := d.Create(ctx, Spec{App: "api", DeployID: 7, Image: image, Port: testdocker.Port})
	if err != nil {
		t.Fatal(err)
	}
	if c := inspect(t, d, id); c.Running || c.Address != "" {
		t.Errorf("created container is already running: %+v", c)
	}

	if err := d.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	c := inspect(t, d, id)
	if !c.Running || c.App != "api" || c.DeployID != 7 || c.Name != env.Instance+"-api-7" {
		t.Errorf("unexpected container: %+v", c)
	}
	if !strings.HasPrefix(c.Address, "127.0.0.1:") {
		t.Errorf("address %q is not private to this machine", c.Address)
	}
	if got := get(t, "http://"+c.Address+"/hello"); got != "good /hello" {
		t.Errorf("app answered %q", got)
	}
	if err := d.EnableRestart(ctx, id); err != nil {
		t.Error(err)
	}
	if err := d.Remove(ctx, id); err == nil {
		t.Fatal("removed a running container")
	}

	// A kept container must work again after a rollback.
	for range 2 { // stopping twice is fine
		if err := d.Stop(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if c := inspect(t, d, id); c.Running || c.ExitCode != 0 {
		t.Errorf("container did not stop cleanly: %+v", c)
	}
	if err := d.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := get(t, "http://"+inspect(t, d, id).Address+"/again"); got != "good /again" {
		t.Errorf("restarted app answered %q", got)
	}

	if err := d.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	for range 2 { // removing twice is fine
		if err := d.Remove(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range list(t, d) {
		if c.ID == id {
			t.Error("removed container is still listed")
		}
	}
}

func testCrash(t *testing.T, d *Docker, env *testdocker.Env) {
	ctx := t.Context()
	image, err := d.Pull(ctx, env.Image(t, "crash", ""))
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.Create(ctx, Spec{App: "broken", DeployID: 8, Image: image, Port: testdocker.Port})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for inspect(t, d, id).Running {
		if time.Now().After(deadline) {
			t.Fatal("container did not exit")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if c := inspect(t, d, id); c.ExitCode != 3 {
		t.Errorf("exit code %d, want 3", c.ExitCode)
	}

	path := filepath.Join(t.TempDir(), "logs", "8.log")
	if err := d.SaveLogs(ctx, id, path); err != nil {
		t.Fatal(err)
	}
	logs, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"starting in mode crash", "this line goes to stderr"} {
		if !strings.Contains(string(logs), want) {
			t.Errorf("logs are missing %q:\n%s", want, logs)
		}
	}

	var listed bool
	for _, c := range list(t, d) {
		listed = listed || c.ID == id
	}
	if !listed {
		t.Error("stopped container is not listed")
	}
}

func testBadPulls(t *testing.T, d *Docker, env *testdocker.Env) {
	good := env.Image(t, "good", otherArch())
	for name, image := range map[string]string{
		"wrong CPU":               good,
		"wrong CPU, plain format": env.PlainImage(t, "good", otherArch()),
		"missing":                 strings.Replace(good, "/app:", "/nothing:", 1),
		"invalid name":            "Not An Image",
	} {
		if _, err := d.Pull(t.Context(), image); err == nil {
			t.Errorf("%s: pull succeeded", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
}

func otherArch() string {
	if runtime.GOARCH == "amd64" {
		return "arm64"
	}
	return "amd64"
}

func inspect(t *testing.T, d *Docker, id string) Container {
	t.Helper()
	c, err := d.Inspect(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func list(t *testing.T, d *Docker) []Container {
	t.Helper()
	containers, err := d.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return containers
}

// get retries for a few seconds, because a started app isn't ready at once.
func get(t *testing.T, url string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err == nil {
				return string(body)
			}
		}
		if ctx.Err() != nil {
			t.Fatalf("no answer from %s: %v", url, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
