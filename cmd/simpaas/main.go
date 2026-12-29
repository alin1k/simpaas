package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

const usage = `simpaas runs your apps on this machine.

  simpaas serve                             start simpaas
  simpaas app add <name> -port <port>       add an app that runs as a container
  simpaas app add <name> -type static       add a frontend made of plain files
  simpaas route add <app> <hostname> [path] choose where an app is reachable
  simpaas deploy <app> <image>              release a new version
  simpaas status                            show apps and recent events

A path is everything by default. Use quotes for a section: '/api/*'
Add -h to a command to see its options.
`

// errUsage means the command was typed wrong and the reason is already printed.
var errUsage = errors.New("usage")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:])
	switch {
	case errors.Is(err, errUsage):
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "simpaas:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	word := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	switch {
	case word(0) == "serve":
		return serve(ctx, args[1:])
	case word(0) == "app" && word(1) == "add":
		return appAdd(ctx, args[2:])
	case word(0) == "route" && word(1) == "add":
		return routeAdd(ctx, args[2:])
	case word(0) == "deploy":
		return deployApp(ctx, args[1:])
	case word(0) == "status":
		return status(ctx, args[1:])
	case word(0) == "help" || word(0) == "-h" || word(0) == "--help":
		fmt.Print(usage)
		return nil
	}
	fmt.Fprint(os.Stderr, usage)
	return errUsage
}

// parse reads a command's options, which may come before, between or after its
// other arguments, and returns those. There must be from least to most of them.
func parse(flags *flag.FlagSet, args []string, arguments string, least, most int) ([]string, error) {
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "usage: simpaas %s %s\n", flags.Name(), arguments)
		flags.PrintDefaults()
	}
	var values []string
	for {
		if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		} else if err != nil {
			return nil, errUsage
		}
		if flags.NArg() == 0 {
			break
		}
		values = append(values, flags.Arg(0))
		args = flags.Args()[1:]
	}
	if len(values) < least || len(values) > most {
		flags.Usage()
		return nil, errUsage
	}
	return values, nil
}

func newFlags(name string) (flags *flag.FlagSet, dataDir *string) {
	flags = flag.NewFlagSet(name, flag.ContinueOnError)
	return flags, flags.String("data", "data", "simpaas's data `folder`")
}
