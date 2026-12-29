package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"simpaas/internal/api"
)

func appAdd(ctx context.Context, args []string) error {
	flags, dataDir := newFlags("app add")
	in := api.AddApp{}
	flags.StringVar(&in.Type, "type", "container", "container or static")
	flags.IntVar(&in.Port, "port", 0, "`port` the app listens on (container apps)")
	flags.StringVar(&in.HealthPath, "health", "", "`path` that answers when the app is ready (container apps, default /)")
	flags.IntVar(&in.HealthSeconds, "timeout", 0, "`seconds` a new version gets to become ready (container apps, default 30)")
	values, err := parse(flags, args, "<name> [options]", 1, 1)
	if err != nil {
		return err
	}
	in.Name = values[0]
	if in.Type == "container" {
		in.HealthPath = cmp.Or(in.HealthPath, "/")
		in.HealthSeconds = cmp.Or(in.HealthSeconds, 30)
	}
	if err := api.NewClient(*dataDir).AddApp(ctx, in); err != nil {
		return err
	}
	fmt.Printf("Added %s. Next, choose where it's reachable:\n  simpaas route add %s <hostname>\n", in.Name, in.Name)
	return nil
}

func routeAdd(ctx context.Context, args []string) error {
	flags, dataDir := newFlags("route add")
	values, err := parse(flags, args, "<app> <hostname> [path]", 2, 3)
	if err != nil {
		return err
	}
	in := api.AddRoute{App: values[0], Hostname: values[1], Path: "/"}
	if len(values) == 3 {
		in.Path = values[2]
	}
	if err := api.NewClient(*dataDir).AddRoute(ctx, in); err != nil {
		return err
	}
	fmt.Printf("%s%s now goes to %s.\n", in.Hostname, in.Path, in.App)
	return nil
}

func deployApp(ctx context.Context, args []string) error {
	flags, dataDir := newFlags("deploy")
	values, err := parse(flags, args, "<app> <image>", 2, 2)
	if err != nil {
		return err
	}
	client := api.NewClient(*dataDir)
	d, err := client.StartDeploy(ctx, api.StartDeploy{App: values[0], Image: values[1]})
	if err != nil {
		return err
	}
	id := d.ID

	var seen int64
	for {
		d, err = client.Deploy(ctx, id, seen)
		if ctx.Err() != nil {
			return fmt.Errorf("stopped watching, but deploy %d carries on; check it with \"simpaas status\"", id)
		}
		if err != nil {
			return fmt.Errorf("lost track of deploy %d: %w", id, err)
		}
		for _, e := range d.Events {
			fmt.Printf("%s  %s\n", e.Time.Format(time.TimeOnly), e.Message)
			seen = e.ID
		}
		if d.Status == "failed" {
			return fmt.Errorf("deploy %d of %s failed", id, d.App)
		}
		if d.Finished() {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func status(ctx context.Context, args []string) error {
	flags, dataDir := newFlags("status")
	if _, err := parse(flags, args, "[options]", 0, 0); err != nil {
		return err
	}
	s, err := api.NewClient(*dataDir).Status(ctx)
	if err != nil {
		return err
	}
	if len(s.Apps) == 0 {
		fmt.Println("No apps yet. Add one with \"simpaas app add\".")
		return nil
	}

	table := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(table, "APP\tTYPE\tSTATE\tDEPLOY\tIMAGE\tADDRESS")
	for _, a := range s.Apps {
		deploy, image := "-", "-"
		if a.Active != nil {
			deploy, image = fmt.Sprint(a.Active.ID), a.Active.Image
		}
		address := cmp.Or(strings.Join(a.URLs, ", "), "-")
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", a.Name, a.Type, a.State, deploy, image, address)
	}
	table.Flush()

	if len(s.Events) == 0 {
		return nil
	}
	fmt.Println("\nRecent events, newest first:")
	table = tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, e := range s.Events {
		about := e.App
		if e.DeployID != 0 {
			about += fmt.Sprintf(" #%d", e.DeployID)
		}
		fmt.Fprintf(table, "  %s\t%s\t%s\n", e.Time.Format("Jan 02 15:04:05"), about, e.Message)
	}
	return table.Flush()
}
