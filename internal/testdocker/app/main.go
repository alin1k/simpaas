// A tiny web app for testing deploys. Its first argument picks how it behaves:
// crash, unhealthy or slow. Anything else works normally.
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	mode := os.Args[1]
	fmt.Println("starting in mode", mode)
	fmt.Fprintln(os.Stderr, "this line goes to stderr")

	switch mode {
	case "crash":
		os.Exit(3)
	case "slow":
		time.Sleep(3 * time.Second)
	}

	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if mode == "unhealthy" {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s", mode, r.URL.Path)
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	go func() { log.Fatal(http.ListenAndServe(":8080", nil)) }()
	<-ctx.Done()
	fmt.Println("stopped cleanly")
}
