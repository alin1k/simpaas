package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustExec(t *testing.T, s *Store, query string) {
	t.Helper()
	if _, err := s.db.Exec(query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func TestReopenKeepsData(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `INSERT INTO apps (name, type) VALUES ('web', 'static')`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var name string
	if err := s.db.QueryRow(`SELECT name FROM apps`).Scan(&name); err != nil || name != "web" {
		t.Fatalf("got %q, %v", name, err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("data folder permissions are %o, want 700", got)
	}
}

func TestRefusesNewerDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `PRAGMA user_version = 999`)
	s.Close()

	if s, err := Open(dir); err == nil {
		s.Close()
		t.Fatal("opened a database from a newer version")
	}
}

func TestSchemaRules(t *testing.T) {
	const setup = `
		INSERT INTO apps (id, name, type, port, health_path, health_timeout_seconds)
			VALUES (1, 'api', 'container', 8080, '/health', 30);
		INSERT INTO apps (id, name, type) VALUES (2, 'web', 'static');
		INSERT INTO routes (app_id, hostname, path) VALUES (1, 'app.localhost', '/api/*');
		INSERT INTO deploys (id, app_id, image) VALUES (1, 1, 'api:1'), (2, 1, 'api:2'), (3, 2, 'web:1');
		INSERT INTO jobs (type, deploy_id, status) VALUES ('deploy', 1, 'running'), ('deploy', 2, 'queued');`

	tests := []struct {
		name    string
		query   string
		allowed bool
	}{
		{"apps can share a hostname", `INSERT INTO routes (app_id, hostname) VALUES (2, 'app.localhost')`, true},
		{"same hostname and path twice", `INSERT INTO routes (app_id, hostname, path) VALUES (2, 'app.localhost', '/api/*')`, false},
		{"route to a missing app", `INSERT INTO routes (app_id, hostname) VALUES (99, 'x.localhost')`, false},
		{"container app without a port", `INSERT INTO apps (name, type) VALUES ('x', 'container')`, false},
		{"static app with a port", `INSERT INTO apps (name, type, port) VALUES ('x', 'static', 80)`, false},
		{"activate own deploy", `UPDATE apps SET active_deploy_id = 1 WHERE id = 1`, true},
		{"activate another app's deploy", `UPDATE apps SET active_deploy_id = 3 WHERE id = 1`, false},
		{"two running jobs", `UPDATE jobs SET status = 'running' WHERE deploy_id = 2`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTest(t)
			mustExec(t, s, setup)
			_, err := s.db.Exec(tt.query)
			if tt.allowed && err != nil {
				t.Fatalf("should be allowed: %v", err)
			}
			if !tt.allowed && err == nil {
				t.Fatal("should be refused")
			}
		})
	}
}

func TestRefusesSecondProcess(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if second, err := Open(dir); err == nil {
		second.Close()
		t.Fatal("opened the same data folder twice")
	}
}

func TestQueueDeployForMissingApp(t *testing.T) {
	s := openTest(t)
	if _, err := s.QueueDeploy("missing", "x:1"); !errors.Is(err, ErrAppNotFound) {
		t.Fatalf("got %v, want ErrAppNotFound", err)
	}
}
