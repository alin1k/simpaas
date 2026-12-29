package caddy

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"simpaas/internal/docker"
	"simpaas/internal/testdocker"
)

func TestCaddy(t *testing.T) {
	env := testdocker.New(t)
	ctx := t.Context()
	d, err := docker.Connect(ctx, env.Instance)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	// An API and two versions of a frontend.
	pinned, err := d.Pull(ctx, env.Image(t, "good", ""))
	if err != nil {
		t.Fatal(err)
	}
	api, err := d.Create(ctx, docker.Spec{App: "api", DeployID: 1, Image: pinned, Port: testdocker.Port})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, api); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	writeSite(t, dataDir, "web/1", "version 1")
	writeSite(t, dataDir, "web/2", "version 2")

	listen := freeAddress(t)
	c, err := New(d, dataDir, listen)
	if err != nil {
		t.Fatal(err)
	}
	routes := func(webVersion string) []Route {
		return []Route{
			// The general route comes first, to prove the order doesn't matter.
			{Hostname: "app.localhost", Path: "/", Folder: "web/" + webVersion},
			{Hostname: "app.localhost", Path: "/api/*", Upstream: d.ContainerName("api", 1) + ":8080"},
			{Hostname: "docs.localhost", Path: "/docs/*", Folder: "web/1"},
			{Hostname: "new.localhost", Path: "/"},
		}
	}
	if err := c.Start(ctx, routes("1")); err != nil {
		t.Fatal(err)
	}

	const page, asset = "text/html,application/xhtml+xml,*/*;q=0.8", "*/*"
	check := func(t *testing.T, host, path, accept string, wantStatus int, wantBody string) {
		t.Helper()
		status, body, err := get(listen, host, path, accept)
		if err != nil {
			t.Fatal(err)
		}
		if status != wantStatus || body != wantBody {
			t.Errorf("%s%s: got %d %q, want %d %q", host, path, status, body, wantStatus, wantBody)
		}
	}

	t.Run("routing", func(t *testing.T) {
		check(t, "app.localhost", "/", page, 200, "version 1")
		check(t, "app.localhost", "/assets/app.js", asset, 200, "script")
		check(t, "app.localhost", "/api/users", asset, 200, "good /api/users")
		check(t, "app.localhost", "/api", asset, 200, "good /api")
		check(t, "app.localhost", "/apix", page, 200, "version 1")
		check(t, "app.localhost", "/settings/profile", page, 200, "version 1")
		check(t, "app.localhost", "/assets/old.js", asset, 404, "")
		check(t, "docs.localhost", "/docs/assets/app.js", asset, 200, "script")
		check(t, "new.localhost", "/", page, 503, "")
		check(t, "unknown.localhost", "/", page, 404, "")
	})

	t.Run("switching drops no requests", func(t *testing.T) {
		var requests, failures atomic.Int64
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				default:
				}
				status, body, err := get(listen, "app.localhost", "/", page)
				requests.Add(1)
				if err != nil || status != 200 || !strings.HasPrefix(body, "version ") {
					failures.Add(1)
					t.Logf("failed request: %d %q %v", status, body, err)
				}
			}
		}()
		for _, version := range []string{"2", "1", "2", "1", "2"} {
			if err := c.Apply(ctx, routes(version)); err != nil {
				t.Error(err)
			}
			check(t, "app.localhost", "/", page, 200, "version "+version)
		}
		close(stop)
		<-done
		t.Logf("%d requests, %d failed", requests.Load(), failures.Load())
		if failures.Load() > 0 {
			t.Fail()
		}
	})

	t.Run("a rejected config changes nothing", func(t *testing.T) {
		err := c.load(ctx, []byte(`{"apps": {"http": {"servers": "broken"}}}`))
		if err == nil {
			t.Fatal("Caddy accepted a broken config")
		}
		t.Log(err)
		check(t, "app.localhost", "/", page, 200, "version 2")
	})

	t.Run("a restarted Caddy keeps its routes", func(t *testing.T) {
		if out, err := exec.Command("docker", "restart", c.container).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, _, err := get(listen, "app.localhost", "/", page); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("Caddy did not come back")
			}
			time.Sleep(50 * time.Millisecond)
		}
		check(t, "app.localhost", "/", page, 200, "version 2")
	})

	t.Run("starting again keeps the same container", func(t *testing.T) {
		before := containerID(t, c.container)
		if err := c.Start(ctx, routes("1")); err != nil {
			t.Fatal(err)
		}
		if containerID(t, c.container) != before {
			t.Error("Caddy was replaced for no reason")
		}
		check(t, "app.localhost", "/", page, 200, "version 1")
	})

	t.Run("apps can't reach the admin API", func(t *testing.T) {
		try := func(port string) error {
			return exec.Command("docker", "run", "--rm", "--network", env.Instance, "--label", "simpaas.instance="+env.Instance,
				image, "nc", "-z", "-w", "2", c.container, port).Run()
		}
		if err := try("80"); err != nil {
			t.Fatalf("the check itself doesn't work: %v", err)
		}
		if err := try("2019"); err == nil {
			t.Error("the admin API is open to other containers")
		}
	})

	t.Run("a stopped app gives 502 and the frontend stays up", func(t *testing.T) {
		if err := d.Stop(ctx, api); err != nil {
			t.Fatal(err)
		}
		check(t, "app.localhost", "/api/users", asset, 502, "")
		check(t, "app.localhost", "/", page, 200, "version 1")
	})
}

func writeSite(t *testing.T, dataDir, folder, index string) {
	t.Helper()
	dir := filepath.Join(dataDir, "sites", folder)
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"index.html": index, "assets/app.js": "script"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func freeAddress(t *testing.T) netip.AddrPort {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return netip.MustParseAddrPort(l.Addr().String())
}

func containerID(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("docker", "inspect", "-f", "{{.Id}}", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

var client = &http.Client{Timeout: 5 * time.Second}

func get(address netip.AddrPort, host, path, accept string) (int, string, error) {
	req, err := http.NewRequest("GET", "http://"+address.String()+path, nil)
	if err != nil {
		return 0, "", err
	}
	req.Host = host
	req.Header.Set("Accept", accept)
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}
