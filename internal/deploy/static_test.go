package deploy

import (
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"simpaas/internal/testdocker"
)

func TestStaticDeploys(t *testing.T) {
	t.Parallel()
	env := testdocker.New(t)
	dir := t.TempDir()
	f := newFixture(t, env, dir)
	listen := f.listen.String()
	// A frontend that shares its domain with the API.
	f.exec(t, `INSERT INTO apps (id, name, type) VALUES (3, 'web', 'static');
		INSERT INTO routes (app_id, hostname, path) VALUES (3, 'web.localhost', '/'), (1, 'web.localhost', '/api/*')`)
	if err := f.engine.Start(t.Context()); err != nil { // tells Caddy
		t.Fatal(err)
	}

	// The pages have the same length, as real builds often do.
	images := map[string]string{}
	for _, page := range []string{"page A", "page B"} {
		images[page] = env.Site(t, "page-"+string(page[5]+32), "", true, map[string]string{
			"site/index.html": page, "site/assets/app.js": "script",
		})
	}
	noIndex := env.Site(t, "no-index", "", true, map[string]string{"site/home.html": "x"})

	request := func(path, etag string) (int, string, string, error) {
		req, err := http.NewRequest("GET", "http://"+listen+path, nil)
		if err != nil {
			return 0, "", "", err
		}
		req.Host = "web.localhost"
		req.Header.Set("Accept", "text/html")
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			return 0, "", "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), resp.Header.Get("ETag"), err
	}
	check := func(t *testing.T, path string, wantStatus int, wantBody string) {
		t.Helper()
		status, body, _, err := request(path, "")
		if err != nil || status != wantStatus || body != wantBody {
			t.Errorf("%s: got %d %q (%v), want %d %q", path, status, body, err, wantStatus, wantBody)
		}
	}
	// checkFolders verifies which versions are still on disk.
	checkFolders := func(t *testing.T, want ...int64) {
		t.Helper()
		var got []string
		entries, _ := os.ReadDir(f.engine.sitesDir + "/web")
		for _, e := range entries {
			got = append(got, e.Name())
		}
		var names []string
		for _, id := range want {
			names = append(names, strconv.FormatInt(id, 10))
		}
		slices.Sort(got)
		slices.Sort(names)
		if !slices.Equal(got, names) {
			t.Errorf("folders are %v, want %v", got, names)
		}
	}

	_, err := f.deploy(t, "web", noIndex)
	wantError(t, err, "no index.html")
	check(t, "/", 503, "")
	checkFolders(t)

	first, err := f.deploy(t, "web", images["page A"])
	if err != nil {
		t.Fatal(err)
	}
	check(t, "/", 200, "page A")
	check(t, "/some/page", 200, "page A")
	_, _, etag, _ := request("/", "")
	if status, _, _, _ := request("/", etag); status != 304 {
		t.Errorf("unchanged page answered %d, want 304", status)
	}

	// From here on, the frontend must answer every request.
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
			status, body, _, err := request("/", "")
			requests.Add(1)
			if err != nil || status != 200 || (body != "page A" && body != "page B") {
				failures.Add(1)
				t.Logf("failed request: %d %q %v", status, body, err)
			}
		}
	}()

	second, err := f.deploy(t, "web", images["page B"])
	if err != nil {
		t.Fatal(err)
	}
	check(t, "/", 200, "page B")
	if status, body, _, _ := request("/", etag); status != 200 || body != "page B" {
		t.Errorf("a browser with the old page got %d %q", status, body)
	}
	checkFolders(t, first, second)

	t.Run("API and frontend deploy independently", func(t *testing.T) {
		if _, err := f.deploy(t, "api", env.Image(t, "one", "")); err != nil {
			t.Fatal(err)
		}
		check(t, "/api/users", 200, "one /api/users")
		check(t, "/", 200, "page B")
		api := f.only(t, "api")
		started := dockerCLI(t, "inspect", "-f", "{{.State.StartedAt}}", api.ID)
		if second, err = f.deploy(t, "web", images["page B"]); err != nil {
			t.Fatal(err)
		}
		if f.only(t, "api").ID != api.ID || dockerCLI(t, "inspect", "-f", "{{.State.StartedAt}}", api.ID) != started {
			t.Error("deploying the frontend touched the API")
		}
		check(t, "/api/users", 200, "one /api/users")
	})

	third, err := f.deploy(t, "web", images["page A"])
	if err != nil {
		t.Fatal(err)
	}
	checkFolders(t, second, third)

	t.Run("failures keep the live version", func(t *testing.T) {
		_, err := f.deploy(t, "web", noIndex)
		wantError(t, err, "no index.html")
		_, err = f.deploy(t, "web", noIndex+"-missing")
		wantError(t, err, "not found")
		f.exec(t, `CREATE TRIGGER fail BEFORE UPDATE OF active_deploy_id ON apps
			BEGIN SELECT raise(ABORT, 'disk full'); END`)
		_, err = f.deploy(t, "web", images["page B"])
		f.exec(t, `DROP TRIGGER fail`)
		wantError(t, err, "disk full")
		check(t, "/", 200, "page A")
		checkFolders(t, second, third)
	})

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
		if _, err := f.store.CloseInterruptedJob(); err != nil {
			t.Fatal(err)
		}
	}
	previous, live, livePage := second, third, "page A"
	for _, tt := range []struct {
		step    string
		newLive bool
	}{
		{"files copied", false},
		{"files ready", false},
		{"visitors switched", false},
		{"new version active", true},
		{"old version removed", true},
	} {
		t.Run("kill at "+tt.step, func(t *testing.T) {
			page := map[string]string{"page A": "page B", "page B": "page A"}[livePage]
			id, err := f.store.QueueDeploy("web", images[page])
			if err != nil {
				t.Fatal(err)
			}
			f.close()
			runUntil(t, tt.step, "kill", dir, env.Instance, listen)
			restart(t)

			want := "failed"
			if tt.newLive {
				previous, live, livePage, want = live, id, page, "succeeded"
			}
			var status string
			if err := f.db.QueryRow(`SELECT status FROM deploys WHERE id = ?`, id).Scan(&status); err != nil || status != want {
				t.Errorf("the deploy is %q, want %q (%v)", status, want, err)
			}
			check(t, "/", 200, livePage)
			checkFolders(t, previous, live)
		})
	}

	close(stop)
	<-done
	t.Logf("%d requests, %d failed", requests.Load(), failures.Load())
	if failures.Load() > 0 {
		t.Fail()
	}

	t.Run("changing routes can't undo a deploy", func(t *testing.T) {
		page := map[string]string{"page A": "page B", "page B": "page A"}[livePage]
		applied := make(chan error, 1)
		f.engine.onStep = func(name string) {
			if name == "visitors switched" { // but not marked active yet
				go func() { applied <- f.engine.ApplyRoutes(t.Context()) }()
				time.Sleep(300 * time.Millisecond)
			}
		}
		id, err := f.deploy(t, "web", images[page])
		if err != nil {
			t.Fatal(err)
		}
		if err := <-applied; err != nil {
			t.Fatal(err)
		}
		live, livePage = id, page
		check(t, "/", 200, livePage)
	})

	t.Run("missing files are downloaded again", func(t *testing.T) {
		if err := os.RemoveAll(f.engine.sitePath("web", live)); err != nil {
			t.Fatal(err)
		}
		restart(t)
		check(t, "/", 200, livePage)
	})
}
