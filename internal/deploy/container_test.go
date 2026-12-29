package deploy

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"simpaas/internal/caddy"
	"simpaas/internal/docker"
	"simpaas/internal/store"
	"simpaas/internal/testdocker"
)

type fixture struct {
	engine *Engine
	store  *store.Store
	db     *sql.DB
	docker *docker.Docker
	listen netip.AddrPort
}

// newFixture starts an engine with two container apps and no deploys.
func newFixture(t *testing.T, env *testdocker.Env, dir string) *fixture {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	f, err := openFixture(t.Context(), dir, env.Instance, l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.close() })
	f.exec(t, `
		INSERT INTO apps (id, name, type, port, health_path, health_timeout_seconds) VALUES
			(1, 'api', 'container', 8080, '/health', 2), (2, 'slow', 'container', 8080, '/health', 15);
		INSERT INTO routes (app_id, hostname) VALUES (1, 'api.localhost'), (2, 'slow.localhost')`)
	if err := f.engine.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return f
}

// openFixture connects an engine to an existing data folder, without starting it.
func openFixture(ctx context.Context, dir, instance, listen string) (*fixture, error) {
	f := &fixture{listen: netip.MustParseAddrPort(listen)}
	var err error
	if f.store, err = store.Open(dir); err != nil {
		return nil, err
	}
	if f.db, err = sql.Open("sqlite", filepath.Join(dir, "simpaas.db")+"?_pragma=busy_timeout(5000)"); err != nil {
		return nil, err
	}
	if f.docker, err = docker.Connect(ctx, instance); err != nil {
		return nil, err
	}
	proxy, err := caddy.New(f.docker, dir, f.listen)
	if err != nil {
		return nil, err
	}
	f.engine = NewEngine(f.store, f.docker, proxy, dir)
	return f, nil
}

func (f *fixture) close() {
	f.docker.Close()
	f.db.Close()
	f.store.Close()
}

func (f *fixture) exec(t *testing.T, query string) {
	t.Helper()
	if _, err := f.db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

// deploy runs one deploy the way the job runner does. It fails the test if two
// versions of the app were ever running together.
func (f *fixture) deploy(t *testing.T, app, image string) (int64, error) {
	t.Helper()
	id, err := f.store.QueueDeploy(app, image)
	if err != nil {
		t.Fatal(err)
	}
	job, err := f.store.StartNextJob()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	watched := make(chan int)
	go func() {
		most := 0
		for ctx.Err() == nil {
			out, _ := exec.CommandContext(ctx, "docker", "ps", "-q",
				"--filter", "label=simpaas.app="+app,
				"--filter", "name="+f.docker.ContainerName(app, 0)[:len(f.docker.ContainerName(app, 0))-1]).Output()
			most = max(most, len(strings.Fields(string(out))))
		}
		watched <- most
	}()
	deployErr := f.engine.Run(t.Context(), job)
	cancel()
	if most := <-watched; most > 1 {
		t.Errorf("%d versions of %s ran at the same time", most, app)
	}
	if err := f.store.FinishJob(job, deployErr); err != nil {
		t.Fatal(err)
	}
	return id, deployErr
}

// check verifies what visitors see and which version the database has.
func (f *fixture) check(t *testing.T, app string, wantStatus int, wantBody string, wantActive int64) {
	t.Helper()
	req, err := http.NewRequest("GET", "http://"+f.listen.String()+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = app + ".localhost"
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus || string(body) != wantBody {
		t.Errorf("visitors get %d %q, want %d %q", resp.StatusCode, body, wantStatus, wantBody)
	}
	var active int64
	if err := f.db.QueryRow(`SELECT coalesce(active_deploy_id, 0) FROM apps WHERE name = ?`, app).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != wantActive {
		t.Errorf("active deploy is %d, want %d", active, wantActive)
	}
}

// only returns the app's single container.
func (f *fixture) only(t *testing.T, app string) docker.Container {
	t.Helper()
	all, err := f.engine.otherContainers(t.Context(), store.App{Name: app}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("%s has %d containers, want 1: %+v", app, len(all), all)
	}
	return all[0]
}

func (f *fixture) checkLogs(t *testing.T, app string, deployID int64, want string) {
	t.Helper()
	logs, err := os.ReadFile(f.engine.logPath(app, deployID))
	if err != nil || !strings.Contains(string(logs), want) {
		t.Errorf("saved logs of deploy %d don't contain %q: %q %v", deployID, want, logs, err)
	}
}

func wantError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error is %v, want it to mention %q", err, want)
	} else {
		t.Log(err)
	}
}

func dockerCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestContainerDeploys(t *testing.T) {
	t.Parallel()
	env := testdocker.New(t)
	f := newFixture(t, env, t.TempDir())
	one, two, crash := env.Image(t, "one", ""), env.Image(t, "two", ""), env.Image(t, "crash", "")

	// Each step continues from the one before.
	id, err := f.deploy(t, "api", crash)
	wantError(t, err, "exited with code 3")
	f.check(t, "api", 503, "", 0)
	f.checkLogs(t, "api", id, "starting in mode crash")

	first, err := f.deploy(t, "api", one)
	if err != nil {
		t.Fatal(err)
	}
	f.check(t, "api", 200, "one /x", first)

	second, err := f.deploy(t, "api", two)
	if err != nil {
		t.Fatal(err)
	}
	f.check(t, "api", 200, "two /x", second)
	f.checkLogs(t, "api", first, "stopped cleanly")
	live := f.only(t, "api")
	if policy := dockerCLI(t, "inspect", "-f", "{{.HostConfig.RestartPolicy.Name}}", live.ID); policy != "unless-stopped" {
		t.Errorf("live container's restart policy is %q", policy)
	}
	started := func() string { return dockerCLI(t, "inspect", "-f", "{{.State.StartedAt}}", live.ID) }
	since := started()

	t.Run("failed pull never touches the live version", func(t *testing.T) {
		_, err := f.deploy(t, "api", two+"-missing")
		wantError(t, err, "not found")
		f.check(t, "api", 200, "two /x", second)
		if f.only(t, "api").ID != live.ID || started() != since {
			t.Error("the live container was replaced or restarted")
		}
	})

	t.Run("crash goes back at once", func(t *testing.T) {
		id, err := f.deploy(t, "api", crash)
		wantError(t, err, "exited with code 3")
		f.check(t, "api", 200, "two /x", second)
		f.checkLogs(t, "api", id, "starting in mode crash")
		if f.only(t, "api").ID != live.ID {
			t.Error("the old container was not kept")
		}
	})

	t.Run("unhealthy goes back after the timeout", func(t *testing.T) {
		_, err := f.deploy(t, "api", env.Image(t, "unhealthy", ""))
		wantError(t, err, "not healthy after 2s: the health check answered 500")
		f.check(t, "api", 200, "two /x", second)
	})

	t.Run("failure after switching visitors goes back", func(t *testing.T) {
		f.exec(t, `CREATE TRIGGER fail BEFORE UPDATE OF active_deploy_id ON apps
			BEGIN SELECT raise(ABORT, 'disk full'); END`)
		_, err := f.deploy(t, "api", one)
		f.exec(t, `DROP TRIGGER fail`)
		wantError(t, err, "disk full")
		f.check(t, "api", 200, "two /x", second)
	})

	t.Run("slow start is given its time", func(t *testing.T) {
		id, err := f.deploy(t, "slow", env.Image(t, "slow", ""))
		if err != nil {
			t.Fatal(err)
		}
		f.check(t, "slow", 200, "slow /x", id)
		f.check(t, "api", 200, "two /x", second)
	})

	t.Run("lost old version is reported", func(t *testing.T) {
		dockerCLI(t, "rm", "-f", live.ID)
		_, err := f.deploy(t, "api", crash)
		wantError(t, err, "the old version is also down: the container for deploy")
		f.check(t, "api", 502, "", second)
	})

	t.Run("next good deploy recovers", func(t *testing.T) {
		id, err := f.deploy(t, "api", one)
		if err != nil {
			t.Fatal(err)
		}
		f.check(t, "api", 200, "one /x", id)
		f.only(t, "api")
	})

	rows, err := f.db.Query(`SELECT deploy_id, level, message FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var level, message string
		if err := rows.Scan(&id, &level, &message); err != nil {
			t.Fatal(err)
		}
		t.Logf("event: deploy %d %-5s %s", id, level, message)
		if strings.HasPrefix(message, "Could not") {
			t.Error("unexpected problem in the event log")
		}
	}
}
