// Package api is how commands talk to a running simpaas. For now it's only
// reachable through a private socket in the data folder, so it needs no login.
package api

import (
	"path/filepath"
	"time"
)

func socketPath(dataDir string) string { return filepath.Join(dataDir, "simpaas.sock") }

type AddApp struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Port          int    `json:"port,omitempty"`
	HealthPath    string `json:"health_path,omitempty"`
	HealthSeconds int    `json:"health_timeout_seconds,omitempty"`
}

type AddRoute struct {
	App      string `json:"app"`
	Hostname string `json:"hostname"`
	Path     string `json:"path"`
}

type StartDeploy struct {
	App   string `json:"app"`
	Image string `json:"image"`
}

type Deploy struct {
	ID     int64   `json:"id"`
	App    string  `json:"app"`
	Image  string  `json:"image"`
	Status string  `json:"status"` // queued, running, succeeded or failed
	Error  string  `json:"error,omitempty"`
	Events []Event `json:"events"`
}

func (d Deploy) Finished() bool { return d.Status == "succeeded" || d.Status == "failed" }

type Event struct {
	ID       int64     `json:"id"`
	App      string    `json:"app,omitempty"`
	DeployID int64     `json:"deploy_id,omitempty"`
	Level    string    `json:"level"` // info or error
	Message  string    `json:"message"`
	Time     time.Time `json:"time"`
}

type Status struct {
	Apps   []App   `json:"apps"`
	Events []Event `json:"events"` // newest first
}

type App struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// State is running or stopped for a container app, live for a static one,
	// and "not deployed" before the first good deploy.
	State  string   `json:"state"`
	Active *Deploy  `json:"active,omitempty"`
	URLs   []string `json:"urls"`
}

type apiError struct {
	Error string `json:"error"`
}
