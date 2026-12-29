package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/netip"
	"os"
	"os/signal"
	"syscall"

	"simpaas/internal/caddy"
	"simpaas/internal/deploy"
	"simpaas/internal/docker"
	"simpaas/internal/jobs"
	"simpaas/internal/store"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: simpaas serve [-data folder] [-listen address]")
		os.Exit(2)
	}
	if err := serve(os.Args[2:]); err != nil {
		log.Fatal(err)
	}
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	dataDir := flags.String("data", "data", "folder for the database and other state")
	listen := netip.MustParseAddrPort("127.0.0.1:8080")
	flags.TextVar(&listen, "listen", listen, "address where visitors reach the apps")
	flags.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(*dataDir)
	if err != nil {
		return err
	}
	defer db.Close()

	dock, err := docker.Connect(ctx, "simpaas")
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

	log.Printf("simpaas ready, apps at http://%s, state in %s", listen, *dataDir)
	if err := jobs.NewRunner(db, engine.Run).Run(ctx); err != nil {
		return err
	}
	log.Print("stopping")
	return nil
}
