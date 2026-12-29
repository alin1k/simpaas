package docker

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"simpaas/internal/testdocker"
)

func testPullFiles(t *testing.T, d *Docker, env *testdocker.Env) {
	site := map[string]string{"site/index.html": "home", "site/assets/app.js": "script", "secret.txt": "outside"}
	for _, tt := range []struct {
		name       string
		arch       string
		provenance bool
	}{
		{"this CPU", "", true},
		{"other CPU", otherArch(), true},
		{"other CPU, plain format", otherArch(), false},
	} {
		dest := filepath.Join(t.TempDir(), "files")
		image := env.Site(t, strings.NewReplacer(" ", "-", ",", "").Replace(strings.ToLower(tt.name)), tt.arch, tt.provenance, site)
		pinned, err := d.PullFiles(t.Context(), image, "/site", dest)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if !strings.Contains(pinned, "/site@sha256:") {
			t.Errorf("%s: image is not pinned: %s", tt.name, pinned)
		}
		for name, want := range map[string]string{"index.html": "home", "assets/app.js": "script"} {
			got, err := os.ReadFile(filepath.Join(dest, name))
			if err != nil || string(got) != want {
				t.Errorf("%s: %s is %q (%v)", tt.name, name, got, err)
			}
		}
		if entries, _ := os.ReadDir(dest); len(entries) != 2 {
			t.Errorf("%s: copied %v, want only the site folder's contents", tt.name, entries)
		}
	}

	for name, files := range map[string]map[string]string{
		"no-folder": {"other/index.html": "home"},
		"not-dir":   {"site": "a file"},
		"link":      {"site/index.html": "home", "site/passwd": "-> /etc/passwd"},
	} {
		_, err := d.PullFiles(t.Context(), env.Site(t, name, "", true, files), "/site", filepath.Join(t.TempDir(), "files"))
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
}

func TestExtractRefusesUnsafeArchives(t *testing.T) {
	for name, header := range map[string]tar.Header{
		"parent path":   {Name: "site/../../evil", Typeflag: tar.TypeReg},
		"absolute path": {Name: "/etc/evil", Typeflag: tar.TypeReg},
		"other folder":  {Name: "sitex/evil", Typeflag: tar.TypeReg},
		"symbolic link": {Name: "site/evil", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		"hard link":     {Name: "site/evil", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"},
		"device":        {Name: "site/evil", Typeflag: tar.TypeChar},
	} {
		var archive bytes.Buffer
		w := tar.NewWriter(&archive)
		if err := w.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		w.Close()
		parent := t.TempDir()
		if err := extract(&archive, "site", filepath.Join(parent, "dest")); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if entries, _ := os.ReadDir(parent); len(entries) != 1 {
			t.Errorf("%s: wrote outside the destination: %v", name, entries)
		}
	}
}

func TestExtractUsesFreshTimes(t *testing.T) {
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	w.WriteHeader(&tar.Header{Name: "site/index.html", Typeflag: tar.TypeReg, ModTime: time.Unix(1, 0)})
	w.Close()
	dest := filepath.Join(t.TempDir(), "dest")
	if err := extract(&archive, "site", dest); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dest, "index.html"))
	if err != nil || time.Since(info.ModTime()) > time.Minute {
		t.Errorf("file time is %v (%v)", info.ModTime(), err)
	}
}
