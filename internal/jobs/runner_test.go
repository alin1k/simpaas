package jobs

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"simpaas/internal/store"
)

// openTest returns a store with one app called "web", plus a direct connection
// for checking what was saved.
func openTest(t *testing.T) (*store.Store, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	db, err := sql.Open("sqlite", filepath.Join(dir, "simpaas.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`INSERT INTO apps (name, type) VALUES ('web', 'static')`); err != nil {
		t.Fatal(err)
	}
	return s, db
}

func queue(t *testing.T, s *store.Store, image string) int64 {
	t.Helper()
	id, err := s.QueueDeploy("web", image)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// checkStatus checks a deploy and its job, which should always agree.
func checkStatus(t *testing.T, db *sql.DB, deployID int64, want string) {
	t.Helper()
	var deploy, job string
	err := db.QueryRow(`SELECT deploys.status, jobs.status FROM deploys
		JOIN jobs ON jobs.deploy_id = deploys.id WHERE deploys.id = ?`, deployID).Scan(&deploy, &job)
	if err != nil {
		t.Fatal(err)
	}
	if deploy != want || job != want {
		t.Errorf("deploy %d is %q and its job is %q, want %q", deployID, deploy, job, want)
	}
}

// start runs r in the background. The returned function stops it and waits.
func start(t *testing.T, r *Runner) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	return func() {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("runner: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("runner did not stop")
		}
	}
}

func receive(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a job")
		return ""
	}
}

func TestRunsJobsInOrderAndContinuesAfterFailure(t *testing.T) {
	s, db := openTest(t)
	first, second, third := queue(t, s, "web:1"), queue(t, s, "web:2"), queue(t, s, "web:3")

	started := make(chan string, 3)
	r := NewRunner(s, func(ctx context.Context, job *store.Job) error {
		var running int
		if err := db.QueryRow(`SELECT count(*) FROM jobs WHERE status = 'running'`).Scan(&running); err != nil || running != 1 {
			t.Errorf("%d jobs running, want 1 (%v)", running, err)
		}
		started <- job.Image
		if job.Image == "web:2" {
			return errors.New("broken")
		}
		return nil
	})
	stop := start(t, r)
	got := []string{receive(t, started), receive(t, started), receive(t, started)}
	stop()

	if want := []string{"web:1", "web:2", "web:3"}; !slices.Equal(got, want) {
		t.Errorf("ran %v, want %v", got, want)
	}
	checkStatus(t, db, first, "succeeded")
	checkStatus(t, db, second, "failed")
	checkStatus(t, db, third, "succeeded")

	var message string
	err := db.QueryRow(`SELECT message FROM events WHERE deploy_id = ? AND level = 'error'`, second).Scan(&message)
	if err != nil || message != "Deploy failed: broken" {
		t.Errorf("error event is %q (%v)", message, err)
	}
}

func TestWakeStartsNewJob(t *testing.T) {
	s, _ := openTest(t)
	started := make(chan string, 1)
	r := NewRunner(s, func(ctx context.Context, job *store.Job) error {
		started <- job.Image
		return nil
	})
	stop := start(t, r)
	defer stop()

	for _, image := range []string{"web:1", "web:2"} {
		queue(t, s, image)
		r.Wake()
		if got := receive(t, started); got != image {
			t.Fatalf("ran %s, want %s", got, image)
		}
	}
}

func TestShutdownMidJobIsRecoveredOnNextStart(t *testing.T) {
	s, db := openTest(t)
	interrupted, waiting := queue(t, s, "web:1"), queue(t, s, "web:2")

	started := make(chan string, 1)
	stop := start(t, NewRunner(s, func(ctx context.Context, job *store.Job) error {
		started <- job.Image
		<-ctx.Done()
		return ctx.Err()
	}))
	receive(t, started)
	stop()
	checkStatus(t, db, interrupted, "running")
	checkStatus(t, db, waiting, "queued")

	stop = start(t, NewRunner(s, func(ctx context.Context, job *store.Job) error {
		started <- job.Image
		return nil
	}))
	if got := receive(t, started); got != "web:2" {
		t.Errorf("ran %s after the restart, want web:2", got)
	}
	stop()
	checkStatus(t, db, interrupted, "failed")
	checkStatus(t, db, waiting, "succeeded")
}

func TestInterruptedAfterActivationCountsAsSuccess(t *testing.T) {
	s, db := openTest(t)
	id := queue(t, s, "web:1")
	if _, err := s.StartNextJob(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE apps SET active_deploy_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseInterruptedJob(); err != nil {
		t.Fatal(err)
	}
	checkStatus(t, db, id, "succeeded")
}
