package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAppChecks(t *testing.T) {
	good := App{Name: "api", Type: "container", Port: 3000, HealthPath: "/health?full=1", HealthTimeout: 30 * time.Second}
	change := func(f func(*App)) App { a := good; f(&a); return a }
	tests := map[string]struct {
		app     App
		allowed bool
	}{
		"container":          {good, true},
		"static":             {App{Name: "web-2", Type: "static"}, true},
		"one letter":         {App{Name: "w", Type: "static"}, true},
		"longest name":       {App{Name: strings.Repeat("a", 40), Type: "static"}, true},
		"name too long":      {App{Name: strings.Repeat("a", 41), Type: "static"}, false},
		"no name":            {App{Type: "static"}, false},
		"path in name":       {App{Name: "../etc", Type: "static"}, false},
		"capital in name":    {App{Name: "Web", Type: "static"}, false},
		"name ends in dash":  {App{Name: "web-", Type: "static"}, false},
		"newline in name":    {App{Name: "web\n", Type: "static"}, false},
		"unknown type":       {App{Name: "x", Type: "lambda"}, false},
		"static with port":   {App{Name: "x", Type: "static", Port: 80}, false},
		"no port":            {change(func(a *App) { a.Port = 0 }), false},
		"port too high":      {change(func(a *App) { a.Port = 70000 }), false},
		"health is a URL":    {change(func(a *App) { a.HealthPath = "http://x/" }), false},
		"health leaves host": {change(func(a *App) { a.HealthPath = "//evil.com/" }), false},
		"health has a space": {change(func(a *App) { a.HealthPath = "/a b" }), false},
		"no timeout":         {change(func(a *App) { a.HealthTimeout = 0 }), false},
	}
	for name, tt := range tests {
		s := openTest(t)
		checkInput(t, name, s.AddApp(tt.app), tt.allowed)
	}

	s := openTest(t)
	if err := s.AddApp(good); err != nil {
		t.Fatal(err)
	}
	checkInput(t, "same name twice", s.AddApp(good), false)
	apps, err := s.Apps()
	good.ID = 1
	if err != nil || len(apps) != 1 || apps[0] != good {
		t.Errorf("saved %+v (%v), want %+v", apps, err, good)
	}
}

func TestRouteChecks(t *testing.T) {
	s := openTest(t)
	if err := s.AddApp(App{Name: "web", Type: "static"}); err != nil {
		t.Fatal(err)
	}
	add := func(host, path string) error { _, err := s.AddRoute("web", host, path); return err }
	for _, tt := range []struct {
		host, path string
		allowed    bool
	}{
		{"app.localhost", "/", true},
		{"App.Localhost", "/*", false}, // the same as the one above
		{"app.localhost", "/api/*", true},
		{"app.localhost", "/a/b.html", true},
		{"a-b.example.co.uk", "", true},
		{"http://x.com", "/", false},
		{"x.com:8080", "/", false},
		{"x.com/path", "/", false},
		{"localhost", "/", false},
		{"*.x.com", "/", false},
		{"{env.HOME}.x.com", "/", false},
		{"", "/", false},
		{"x.com", "api", false},
		{"x.com", "/api/", false},
		{"x.com", "/api*", false},
		{"x.com", "/*/x", false},
		{"x.com", "/a/../b", false},
		{"x.com", "/a//b", false},
		{"x.com", "/{path}", false},
	} {
		checkInput(t, tt.host+" "+tt.path, add(tt.host, tt.path), tt.allowed)
	}
	if _, err := s.AddRoute("missing", "y.com", "/"); !errors.Is(err, ErrAppNotFound) {
		t.Errorf("route to a missing app: %v", err)
	}
}

func checkInput(t *testing.T, name string, err error, allowed bool) {
	t.Helper()
	if allowed && err != nil {
		t.Errorf("%s: should be allowed: %v", name, err)
	}
	if !allowed && !errors.As(err, new(InputError)) {
		t.Errorf("%s: should be refused as bad input, got %v", name, err)
	}
}
