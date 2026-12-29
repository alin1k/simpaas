package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"syscall"
)

// Client sends commands to the simpaas using a data folder.
type Client struct {
	dataDir string
	http    http.Client
}

func NewClient(dataDir string) *Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socketPath(dataDir))
	}
	return &Client{dataDir: dataDir, http: http.Client{Transport: &http.Transport{DialContext: dial}}}
}

func (c *Client) AddApp(ctx context.Context, in AddApp) error {
	return c.do(ctx, "POST", "/apps", in, nil)
}

func (c *Client) AddRoute(ctx context.Context, in AddRoute) error {
	return c.do(ctx, "POST", "/routes", in, nil)
}

func (c *Client) StartDeploy(ctx context.Context, in StartDeploy) (Deploy, error) {
	var out Deploy
	err := c.do(ctx, "POST", "/deploys", in, &out)
	return out, err
}

// Deploy returns a deploy and its events after the given event ID.
func (c *Client) Deploy(ctx context.Context, id, after int64) (Deploy, error) {
	var out Deploy
	err := c.do(ctx, "GET", fmt.Sprintf("/deploys/%d?after=%d", id, after), nil, &out)
	return out, err
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	var out Status
	err := c.do(ctx, "GET", "/status", nil, &out)
	return out, err
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return err
		}
	}
	// The host is never looked up, because every request goes to the socket.
	req, err := http.NewRequestWithContext(ctx, method, "http://simpaas"+path, &body)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("simpaas isn't running with the data folder %q; start it with \"simpaas serve\", or pick another folder with -data", c.dataDir)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		var problem apiError
		if err := json.NewDecoder(resp.Body).Decode(&problem); err != nil || problem.Error == "" {
			return fmt.Errorf("simpaas answered %s", resp.Status)
		}
		return errors.New(problem.Error)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
