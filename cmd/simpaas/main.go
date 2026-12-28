package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"simpaas/internal/docker"
	"simpaas/internal/jobs"
	"simpaas/internal/store"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: simpaas serve [-data folder]")
		os.Exit(2)
	}
	if err := serve(os.Args[2:]); err != nil {
		log.Fatal(err)
	}
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	dataDir := flags.String("data", "data", "folder for the database and other state")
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

	log.Printf("simpaas ready, state in %s", *dataDir)
	if err := jobs.NewRunner(db, runDeploy).Run(ctx); err != nil {
		return err
	}
	log.Print("stopping")
	return nil
}

// runDeploy is a placeholder until the deploy flow exists.
func runDeploy(ctx context.Context, job *store.Job) error {
	return errors.New("deploying is not built yet")
}
