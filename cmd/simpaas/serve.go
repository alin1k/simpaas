package main

import (
	"context"
	"log"
	"net/netip"

	"simpaas/internal/api"
	"simpaas/internal/caddy"
	"simpaas/internal/deploy"
	"simpaas/internal/docker"
	"simpaas/internal/jobs"
	"simpaas/internal/store"
)

func serve(ctx context.Context, args []string) error {
	flags, dataDir := newFlags("serve")
	listen := netip.MustParseAddrPort("127.0.0.1:8080")
	flags.TextVar(&listen, "listen", listen, "`address` where visitors reach the apps")
	instance := flags.String("instance", "simpaas", "`name` for everything created in Docker; only change it to run a second simpaas")
	if _, err := parse(flags, args, "[options]", 0, 0); err != nil {
		return err
	}

	db, err := store.Open(*dataDir)
	if err != nil {
		return err
	}
	defer db.Close()

	dock, err := docker.Connect(ctx, *instance)
	if err != nil {
		return err
	}
	defer dock.Close()

	proxy, err := caddy.New(dock, *dataDir, listen)
	if err != nil {
		return err
	}
	engine := deploy.NewEngine(db, dock, proxy, *dataDir)
	if err := engine.Start(ctx); err != nil {
		return err
	}
	runner := jobs.NewRunner(db, engine.Run)

	commands := api.NewServer(db, engine, runner, listen)
	if err := commands.Listen(*dataDir); err != nil {
		return err
	}
	defer commands.Close()

	log.Printf("simpaas ready, apps at http://%s, state in %s", listen, *dataDir)
	if err := runner.Run(ctx); err != nil {
		return err
	}
	log.Print("stopping")
	return nil
}
