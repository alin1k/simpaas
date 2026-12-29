package caddy

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
)

// Route sends requests for a hostname and path to one app. Exactly one of
// Upstream and Folder is set, or neither if the app has no working version yet.
type Route struct {
	Hostname string
	Path     string // "/" for everything, "/api/*" for a section, or an exact path
	Upstream string // container name and port
	Folder   string // below the sites folder, such as web/12
}

type object = map[string]any

// buildConfig returns the whole Caddy config. Every change replaces all of it,
// so what Caddy does can't drift from what the database says.
func buildConfig(routes []Route) ([]byte, error) {
	// Caddy uses the first match, so the most specific paths go first.
	routes = slices.Clone(routes)
	slices.SortStableFunc(routes, func(a, b Route) int { return specificity(b) - specificity(a) })

	var handlers []object
	for _, r := range routes {
		match := object{"host": []string{r.Hostname}}
		if r.Path != "/" {
			match["path"] = pathPatterns(r.Path)
		}
		handlers = append(handlers, object{
			"match":    []object{match},
			"handle":   []object{subroute(routeHandlers(r)...)},
			"terminal": true,
		})
	}
	// Without this, Caddy answers unknown hostnames with an empty success.
	handlers = append(handlers, object{"handle": []object{status(404)}})

	return json.MarshalIndent(object{
		"admin": object{"config": object{"persist": false}},
		"apps": object{"http": object{
			// How long a config change waits for open requests to finish.
			"grace_period": "10s",
			"servers": object{"apps": object{
				"listen":          []string{":80"},
				"automatic_https": object{"disable": true}, // until there's a real domain
				"routes":          handlers,
			}},
		}},
	}, "", "  ")
}

// specificity ranks longer paths higher, and "/api" above "/api/*".
func specificity(r Route) int {
	section, isSection := strings.CutSuffix(strings.TrimSuffix(r.Path, "/"), "/*")
	if isSection {
		return 2 * len(section)
	}
	return 2*len(section) + 1
}

// pathPatterns makes "/api/*" match "/api" too.
func pathPatterns(p string) []string {
	if section, ok := strings.CutSuffix(p, "/*"); ok && section != "" {
		return []string{section, p}
	}
	return []string{p}
}

func routeHandlers(r Route) []object {
	switch {
	case r.Upstream != "":
		return []object{handle(object{
			"handler":   "reverse_proxy",
			"upstreams": []object{{"dial": r.Upstream}},
		})}
	case r.Folder != "":
		return staticHandlers(r)
	default:
		return []object{handle(status(503))}
	}
}

// staticHandlers serves a built frontend: existing files as they are, index.html
// for pages the frontend's own router handles, and 404 for missing assets.
func staticHandlers(r Route) []object {
	root := path.Join(sitesInContainer, r.Folder)
	files := object{"handler": "file_server", "root": root}

	// Browsers keep a copy but check it's current each time, so a deploy shows
	// up at once. The check is cheap when nothing changed.
	routes := []object{handle(object{
		"handler":  "headers",
		"response": object{"set": object{"Cache-Control": []string{"no-cache"}}},
	})}
	// A site under /docs/* has its files at the top of its folder.
	if section, ok := strings.CutSuffix(r.Path, "/*"); ok && section != "" {
		routes = append(routes, handle(object{"handler": "rewrite", "strip_path_prefix": section}))
	}
	return append(routes,
		object{
			"match": []object{{"file": object{
				"root":      root,
				"try_files": []string{"{http.request.uri.path}", "{http.request.uri.path}/index.html"},
			}}},
			"handle":   []object{{"handler": "rewrite", "uri": "{http.matchers.file.relative}"}, files},
			"terminal": true,
		},
		object{
			// Browsers ask for HTML when opening a page, but not for scripts,
			// styles or API calls.
			"match": []object{{
				"method": []string{"GET", "HEAD"},
				"header": object{"Accept": []string{"*text/html*"}},
			}},
			"handle":   []object{{"handler": "rewrite", "uri": "/index.html"}, files},
			"terminal": true,
		},
		handle(status(404)),
	)
}

func handle(handlers ...object) object { return object{"handle": handlers} }

func subroute(routes ...object) object {
	return object{"handler": "subroute", "routes": routes}
}

func status(code int) object {
	return object{"handler": "static_response", "status_code": code}
}
