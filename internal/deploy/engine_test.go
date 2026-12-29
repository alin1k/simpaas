package deploy

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"simpaas/internal/caddy"
	"simpaas/internal/docker"
	"simpaas/internal/store"
)

func TestRoutesFollowActiveDeploys(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db, err := sql.Open("sqlite", filepath.Join(dir, "simpaas.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
		INSERT INTO apps (id, name, type, port, health_path, health_timeout_seconds)
			VALUES (1, 'api', 'container', 3000, '/health', 30);
		INSERT INTO apps (id, name, type) VALUES (2, 'web', 'static'), (3, 'new', 'static');
		INSERT INTO deploys (id, app_id, image) VALUES (5, 1, 'api:1'), (6, 2, 'web:1'), (7, 2, 'web:2');
		UPDATE apps SET active_deploy_id = 5 WHERE id = 1;
		UPDATE apps SET active_deploy_id = 6 WHERE id = 2;
		INSERT INTO routes (app_id, hostname, path) VALUES
			(1, 'app.localhost', '/api/*'), (2, 'app.localhost', '/'), (3, 'new.localhost', '/')`)
	if err != nil {
		t.Fatal(err)
	}

	got, err := NewEngine(s, &docker.Docker{}, nil, dir).routes(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []caddy.Route{
		{Hostname: "app.localhost", Path: "/api/*", Upstream: "-api-5:3000"},
		{Hostname: "app.localhost", Path: "/", Folder: "web/6"},
		{Hostname: "new.localhost", Path: "/"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}
