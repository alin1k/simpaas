package deploy

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"simpaas/internal/jobs"
	"simpaas/internal/testdocker"
)

// TestMain lets this test program also act as a simpaas that dies on purpose:
// the recovery tests start it again with these variables set.
func TestMain(m *testing.M) {
	if step := os.Getenv("TEST_STOP_AT"); step != "" {
		err := runAndStopAt(step, os.Getenv("TEST_STOP_HOW"))
		fmt.Fprintln(os.Stderr, "simpaas ended:", err)
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runAndStopAt(step, how string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f, err := openFixture(ctx, os.Getenv("TEST_DIR"), os.Getenv("TEST_INSTANCE"), os.Getenv("TEST_LISTEN"))
	if err != nil {
		return err
	}
	defer f.close()
	f.engine.onStep = func(name string) {
		if name != step {
			return
		}
		if how == "kill" {
			syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {} // never carry on
		}
		cancel() // what serve does on SIGTERM
	}
	if err := f.engine.Start(ctx); err != nil {
		return err
	}
	return jobs.NewRunner(f.store, f.engine.Run).Run(ctx)
}

// runUntil starts another simpaas process, which must stop at the given step of
// the queued deploy.
func runUntil(t *testing.T, step, how, dir, instance, listen string) {
	t.Helper()
	simpaas := exec.Command(os.Args[0])
	simpaas.Env = append(os.Environ(), "TEST_STOP_AT="+step, "TEST_STOP_HOW="+how,
		"TEST_DIR="+dir, "TEST_INSTANCE="+instance, "TEST_LISTEN="+listen)
	out, err := simpaas.CombinedOutput()
	killed := simpaas.ProcessState.Sys().(syscall.WaitStatus).Signaled()
	if killed != (how == "kill") || (!killed && err != nil) {
		t.Fatalf("simpaas did not stop as planned: %v\n%s", err, out)
	}
}

func TestRecovery(t *testing.T) {
	t.Parallel()
	env := testdocker.New(t)
	dir := t.TempDir()
	f := newFixture(t, env, dir)
	listen := f.listen.String()
	images := map[string]string{}
	for _, mode := range []string{"one", "two", "crash"} {
		images[mode] = env.Image(t, mode, "")
	}
	live, err := f.deploy(t, "api", images["one"])
	if err != nil {
		t.Fatal(err)
	}
	liveMode := "one"

	restart := func(t *testing.T) {
		t.Helper()
		f.close()
		var err error
		if f, err = openFixture(t.Context(), dir, env.Instance, listen); err != nil {
			t.Fatal(err)
		}
		if err := f.engine.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// checkLive waits for the live version to answer, then checks nothing else
	// is left.
	checkLive := func(t *testing.T) {
		t.Helper()
		c := f.only(t, "api")
		if !c.Running || c.DeployID != live {
			t.Fatalf("container is %+v, want deploy %d running", c, live)
		}
		get(t, "http://"+c.Address+"/health")
		f.check(t, "api", 200, liveMode+" /x", live)
		if policy := dockerCLI(t, "inspect", "-f", "{{.HostConfig.RestartPolicy.Name}}", c.ID); policy != "unless-stopped" {
			t.Errorf("restart policy is %q", policy)
		}
	}

	for _, tt := range []struct {
		step    string
		how     string
		crash   bool // deploy a version that crashes
		newLive bool // the new version should survive
	}{
		{step: "image downloaded", how: "kill"},
		{step: "new container created", how: "kill"},
		{step: "old version stopped", how: "kill"},
		{step: "old version stopped", how: "shutdown"},
		{step: "new version started", how: "kill"},
		{step: "new version healthy", how: "kill"},
		{step: "visitors switched", how: "kill"},
		{step: "failed version removed", how: "kill", crash: true},
		{step: "new version active", how: "kill", newLive: true},
		{step: "old version removed", how: "kill", newLive: true},
	} {
		t.Run(tt.how+" at "+tt.step, func(t *testing.T) {
			mode := map[string]string{"one": "two", "two": "one"}[liveMode]
			if tt.crash {
				mode = "crash"
			}
			id, err := f.store.QueueDeploy("api", images[mode])
			if err != nil {
				t.Fatal(err)
			}
			f.close()

			runUntil(t, tt.step, tt.how, dir, env.Instance, listen)

			restart(t)
			var status string
			if err := f.db.QueryRow(`SELECT status FROM deploys WHERE id = ?`, id).Scan(&status); err != nil || status != "running" {
				t.Errorf("before the runner starts, the deploy is %q (%v)", status, err)
			}
			if _, err := f.store.CloseInterruptedJob(); err != nil {
				t.Fatal(err)
			}
			want := "failed"
			if tt.newLive {
				live, liveMode, want = id, mode, "succeeded"
			}
			if err := f.db.QueryRow(`SELECT status FROM deploys WHERE id = ?`, id).Scan(&status); err != nil || status != want {
				t.Errorf("the deploy is %q, want %q (%v)", status, want, err)
			}
			checkLive(t)
		})
	}

	t.Run("ordinary restart leaves the app alone", func(t *testing.T) {
		started := func() string {
			return dockerCLI(t, "inspect", "-f", "{{.Id}} {{.State.StartedAt}}", f.only(t, "api").ID)
		}
		before := started()
		restart(t)
		if after := started(); after != before {
			t.Errorf("container changed from %s to %s", before, after)
		}
	})

	t.Run("missing container and image are brought back", func(t *testing.T) {
		c := f.only(t, "api")
		image := dockerCLI(t, "inspect", "-f", "{{.Config.Image}}", c.ID)
		dockerCLI(t, "rm", "-f", c.ID)
		dockerCLI(t, "rmi", "-f", image)
		restart(t)
		checkLive(t)
	})

	t.Run("one broken app doesn't hold up the others", func(t *testing.T) {
		f.exec(t, `INSERT INTO deploys (id, app_id, image) VALUES (900, 2, 'x');
			UPDATE apps SET active_deploy_id = 900 WHERE id = 2`)
		dockerCLI(t, "stop", f.only(t, "api").ID)
		restart(t)
		checkLive(t)
		var message string
		err := f.db.QueryRow(`SELECT message FROM events WHERE app_id = 2`).Scan(&message)
		if err != nil || !strings.Contains(message, "exact image is unknown") {
			t.Errorf("event is %q (%v)", message, err)
		}
	})

	t.Run("another data folder touches nothing", func(t *testing.T) {
		before := f.only(t, "api")
		other, err := openFixture(t.Context(), t.TempDir(), env.Instance, listen)
		if err != nil {
			t.Fatal(err)
		}
		defer other.close()
		// The same app name, but none of these deploys.
		other.exec(t, `INSERT INTO apps (name, type, port, health_path, health_timeout_seconds)
			VALUES ('api', 'container', 8080, '/health', 2)`)
		if err := other.engine.recoverApps(t.Context()); err != nil {
			t.Fatal(err)
		}
		if after := f.only(t, "api"); after != before {
			t.Errorf("container changed from %+v to %+v", before, after)
		}
	})
}

// get waits for an app that has just started.
func get(t *testing.T, url string) {
	t.Helper()
	var err error
	for range 50 {
		if err = checkHealth(t.Context(), url); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal(err)
}
