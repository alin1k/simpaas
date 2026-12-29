package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"time"

	"simpaas/internal/deploy"
	"simpaas/internal/jobs"
	"simpaas/internal/store"
)

type Server struct {
	store  *store.Store
	engine *deploy.Engine
	runner *jobs.Runner
	listen netip.AddrPort // where visitors reach the apps
	http   http.Server
}

func NewServer(s *store.Store, e *deploy.Engine, r *jobs.Runner, listen netip.AddrPort) *Server {
	server := &Server{store: s, engine: e, runner: r, listen: listen}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", server.status)
	mux.HandleFunc("POST /apps", server.addApp)
	mux.HandleFunc("POST /routes", server.addRoute)
	mux.HandleFunc("POST /deploys", server.startDeploy)
	mux.HandleFunc("GET /deploys/{id}", server.getDeploy)
	server.http = http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return server
}

// Listen starts answering on the data folder's private socket.
func (s *Server) Listen(dataDir string) error {
	path := socketPath(dataDir)
	// A crash leaves the old socket behind. The data folder's lock guarantees
	// that no other simpaas is using it.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove old socket: %w", err)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("open socket: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		listener.Close()
		return fmt.Errorf("protect socket: %w", err)
	}
	go func() {
		if err := s.http.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			log.Printf("commands stopped working: %v", err)
		}
	}()
	return nil
}

// Close stops accepting commands and gives current ones a moment to finish.
func (s *Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.http.Shutdown(ctx)
}

func (s *Server) addApp(w http.ResponseWriter, r *http.Request) {
	var in AddApp
	if !read(w, r, &in) {
		return
	}
	err := s.store.AddApp(store.App{
		Name: in.Name, Type: in.Type, Port: in.Port, HealthPath: in.HealthPath,
		HealthTimeout: time.Duration(in.HealthSeconds) * time.Second,
	})
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusCreated, struct{}{})
}

func (s *Server) addRoute(w http.ResponseWriter, r *http.Request) {
	var in AddRoute
	if !read(w, r, &in) {
		return
	}
	id, err := s.store.AddRoute(in.App, in.Hostname, in.Path)
	if err != nil {
		fail(w, err)
		return
	}
	if err := s.engine.ApplyRoutes(r.Context()); err != nil {
		// Don't keep a route that isn't working.
		fail(w, errors.Join(err, s.store.DeleteRoute(id)))
		return
	}
	reply(w, http.StatusCreated, struct{}{})
}

func (s *Server) startDeploy(w http.ResponseWriter, r *http.Request) {
	var in StartDeploy
	if !read(w, r, &in) {
		return
	}
	id, err := s.store.QueueDeploy(in.App, in.Image)
	if err != nil {
		fail(w, err)
		return
	}
	s.runner.Wake()
	reply(w, http.StatusAccepted, Deploy{ID: id, App: in.App, Image: in.Image, Status: "queued"})
}

// getDeploy returns a deploy with its events. The after parameter leaves out
// events the caller has already seen.
func (s *Server) getDeploy(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		reply(w, http.StatusBadRequest, apiError{"the deploy ID must be a number"})
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)

	// Read the status first: once it says finished, all events are there.
	d, found, err := s.store.Deploy(id)
	if err != nil {
		fail(w, err)
		return
	}
	if !found {
		reply(w, http.StatusNotFound, apiError{fmt.Sprintf("there is no deploy %d", id)})
		return
	}
	events, err := s.store.DeployEvents(id, after)
	if err != nil {
		fail(w, err)
		return
	}
	out := deployOut(d)
	out.Events = eventsOut(events)
	reply(w, http.StatusOK, out)
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	out, err := s.buildStatus(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, out)
}

func (s *Server) buildStatus(ctx context.Context) (Status, error) {
	apps, err := s.store.Apps()
	if err != nil {
		return Status{}, err
	}
	routes, err := s.store.Routes()
	if err != nil {
		return Status{}, err
	}
	events, err := s.store.RecentEvents(10)
	if err != nil {
		return Status{}, err
	}
	running, err := s.engine.Running(ctx)
	if err != nil {
		return Status{}, err
	}

	urls := map[string][]string{}
	for _, route := range routes {
		urls[route.AppName] = append(urls[route.AppName], s.url(route))
	}
	out := Status{Apps: []App{}, Events: eventsOut(events)}
	for _, a := range apps {
		app := App{Name: a.Name, Type: a.Type, URLs: urls[a.Name]}
		switch {
		case a.ActiveDeployID == 0:
			app.State = "not deployed"
		case a.Type == "static":
			app.State = "live"
		case running[a.ActiveDeployID]:
			app.State = "running"
		default:
			app.State = "stopped"
		}
		if a.ActiveDeployID != 0 {
			d, _, err := s.store.Deploy(a.ActiveDeployID)
			if err != nil {
				return Status{}, err
			}
			active := deployOut(d)
			app.Active = &active
		}
		out.Apps = append(out.Apps, app)
	}
	return out, nil
}

func (s *Server) url(r store.Route) string {
	port := ""
	if s.listen.Port() != 80 {
		port = fmt.Sprintf(":%d", s.listen.Port())
	}
	return "http://" + r.Hostname + port + r.Path
}

func deployOut(d store.Deploy) Deploy {
	return Deploy{ID: d.ID, App: d.App, Image: d.Image, Status: d.Status, Error: d.Error}
}

func eventsOut(events []store.Event) []Event {
	out := []Event{}
	for _, e := range events {
		out = append(out, Event{ID: e.ID, App: e.App, DeployID: e.DeployID, Level: e.Level, Message: e.Message, Time: e.Time})
	}
	return out
}

// read decodes the request into v, or answers with an error and returns false.
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		reply(w, http.StatusBadRequest, apiError{"could not read the request: " + err.Error()})
		return false
	}
	return true
}

// fail answers with an error, and logs it if it isn't the user's to fix.
func fail(w http.ResponseWriter, err error) {
	var input store.InputError
	switch {
	case errors.Is(err, store.ErrAppNotFound):
		reply(w, http.StatusNotFound, apiError{store.ErrAppNotFound.Error()})
	case errors.As(err, &input):
		reply(w, http.StatusBadRequest, apiError{input.Error()})
	default:
		log.Printf("command failed: %v", err)
		reply(w, http.StatusInternalServerError, apiError{err.Error()})
	}
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
