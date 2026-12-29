package store

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// InputError is a problem the user can fix. Its message is meant for them.
type InputError struct{ message string }

func (e InputError) Error() string { return e.message }

func invalid(format string, args ...any) error {
	return InputError{fmt.Sprintf(format, args...)}
}

var (
	// App names end up in container names and folder names.
	appName  = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
	hostname = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// Printable characters without spaces, starting with a single slash.
	healthPath = regexp.MustCompile(`^/([!-.0-~][!-~]*)?$`)
	// One or more segments, optionally ending in /* for a whole section.
	routePath = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+(/\*)?$`)
)

func checkApp(a App) error {
	if !appName.MatchString(a.Name) {
		return invalid("app name %q must be 1 to 40 lowercase letters, digits or dashes, starting with a letter and not ending with a dash", a.Name)
	}
	switch a.Type {
	case "container":
		if a.Port < 1 || a.Port > 65535 {
			return invalid("a container app needs the port it listens on, from 1 to 65535")
		}
		if _, err := url.ParseRequestURI(a.HealthPath); err != nil || !healthPath.MatchString(a.HealthPath) {
			return invalid("health path %q must be a path such as /health", a.HealthPath)
		}
		if a.HealthTimeout < time.Second || a.HealthTimeout%time.Second != 0 {
			return invalid("the health timeout must be a whole number of seconds, at least 1")
		}
	case "static":
		if a.Port != 0 || a.HealthPath != "" || a.HealthTimeout != 0 {
			return invalid("a static app has no port or health check")
		}
	default:
		return invalid("app type %q must be container or static", a.Type)
	}
	return nil
}

// cleanRoute returns the hostname and path the way they are stored. Caddy
// accepts nonsense here without complaint, so this is the only check.
func cleanRoute(host, path string) (string, string, error) {
	host = strings.ToLower(host)
	if len(host) > 253 || !hostname.MatchString(host) {
		return "", "", invalid("hostname %q must look like app.example.com, without http:// or a port", host)
	}
	if path == "" || path == "/*" {
		path = "/"
	}
	if path != "/" && !routePath.MatchString(path) {
		return "", "", invalid("path %q must look like /, /api/* or /exact/page", path)
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return "", "", invalid("path %q can't contain . or .. segments", path)
		}
	}
	return host, path, nil
}
