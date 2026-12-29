package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"simpaas/internal/testdocker"
)

// TestCommands uses the real program the way a person would.
func TestCommands(t *testing.T) {
	env := testdocker.New(t)
	dir := t.TempDir()
	binary := filepath.Join(dir, "simpaas")
	if out, err := exec.Command("go", "build", "-race", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	data := filepath.Join(dir, "d")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := l.Addr().String()
	l.Close()

	simpaas := func(t *testing.T, wantExit int, wantOutput string, args ...string) {
		t.Helper()
		cmd := exec.Command(binary, append(args, "-data", data)...)
		out, _ := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code != wantExit || !strings.Contains(string(out), wantOutput) {
			t.Errorf("simpaas %s: exit %d, want %d, with %q in:\n%s", strings.Join(args, " "), code, wantExit, wantOutput, out)
		} else {
			t.Logf("$ simpaas %s\n%s", strings.Join(args, " "), out)
		}
	}
	serve := func(t *testing.T) *exec.Cmd {
		t.Helper()
		cmd := exec.Command(binary, "serve", "-data", data, "-listen", listen, "-instance", env.Instance)
		var log bytes.Buffer
		cmd.Stdout, cmd.Stderr = &log, &log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cmd.Process.Kill()
			cmd.Wait()
			if strings.Contains(log.String(), "DATA RACE") || t.Failed() {
				t.Errorf("serve printed:\n%s", log.String())
			}
		})
		for range 200 {
			if exec.Command(binary, "status", "-data", data).Run() == nil {
				return cmd
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("simpaas did not start")
		return nil
	}
	visit := func(t *testing.T, path, accept, want string) {
		t.Helper()
		req, err := http.NewRequest("GET", "http://"+listen+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "app.localhost"
		req.Header.Set("Accept", accept)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if body, _ := io.ReadAll(resp.Body); string(body) != want {
			t.Errorf("%s answered %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}

	simpaas(t, 1, "isn't running", "status")
	running := serve(t)
	simpaas(t, 0, "No apps yet", "status")

	simpaas(t, 0, "Added api", "app", "add", "api", "-port", "8080", "-health", "/health", "-timeout", "5")
	simpaas(t, 0, "Added web", "app", "add", "-type", "static", "web")
	simpaas(t, 0, "now goes to api", "route", "add", "api", "app.localhost", "/api/*")
	simpaas(t, 0, "now goes to web", "route", "add", "web", "app.localhost")
	simpaas(t, 0, "Deploy succeeded", "deploy", "api", env.Image(t, "one", ""))
	simpaas(t, 0, "Deploy succeeded", "deploy", "web",
		env.Site(t, "home", "", true, map[string]string{"site/index.html": "home"}))
	visit(t, "/api/users", "*/*", "one /api/users")
	visit(t, "/some/page", "text/html", "home")

	simpaas(t, 1, "exited with code 3", "deploy", "api", env.Image(t, "crash", ""))
	visit(t, "/api/users", "*/*", "one /api/users")
	simpaas(t, 0, "running", "status")

	// Mistakes.
	simpaas(t, 2, "usage: simpaas app add", "app", "add")
	simpaas(t, 2, "simpaas runs your apps", "nonsense")
	simpaas(t, 1, "needs the port", "app", "add", "other")
	simpaas(t, 1, "already an app called api", "app", "add", "api", "-port", "1")
	simpaas(t, 1, "already belongs to web", "route", "add", "api", "app.localhost")
	simpaas(t, 1, "no app with that name", "deploy", "missing", "x")
	simpaas(t, 1, "is simpaas already running?", "serve", "-instance", env.Instance)

	// After a crash, the old socket file is in the way.
	if info, err := os.Stat(filepath.Join(data, "simpaas.sock")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket is not private: %v %v", info, err)
	}
	running.Process.Signal(syscall.SIGKILL)
	running.Wait()
	simpaas(t, 1, "isn't running", "status")
	running = serve(t)
	simpaas(t, 0, "running", "status")

	running.Process.Signal(syscall.SIGTERM)
	if err := running.Wait(); err != nil {
		t.Errorf("simpaas did not stop cleanly: %v", err)
	}
	visit(t, "/api/users", "*/*", "one /api/users")
}
