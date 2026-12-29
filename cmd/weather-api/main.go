// Command weather-api serves current weather lookups over HTTP.
//
// All logic lives in internal/app so it can be unit tested; this file only connects the
// process environment and signals to it.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ezavgorodniy/weather-api/internal/app"
)

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run exists so the deferred signal cleanup happens before main calls os.Exit.
func run() error {
	// SIGTERM is what Docker and Kubernetes send on stop; SIGINT is Ctrl+C.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return app.Run(ctx, os.LookupEnv, os.Stdout)
}
