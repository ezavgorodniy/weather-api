package app

import (
	"context"
	"fmt"
	"io"
	"net"

	"github.com/ezavgorodniy/weather-api/internal/config"
	"github.com/ezavgorodniy/weather-api/internal/httpapi"
)

// Run loads configuration through lookupEnvironment, starts the HTTP server, and blocks
// until ctx is cancelled and the server has shut down. Status lines go to output.
func Run(ctx context.Context, lookupEnvironment config.LookupEnvFunc, output io.Writer) error {
	serviceConfig, err := config.Load(lookupEnvironment)
	if err != nil {
		return err
	}

	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", serviceConfig.HTTPAddress)
	if err != nil {
		return fmt.Errorf("listen on %q: %w", serviceConfig.HTTPAddress, err)
	}
	_, _ = fmt.Fprintf(output, "listening on %s\n", listener.Addr())

	return NewServer(serviceConfig, httpapi.NewRouter()).Serve(ctx, listener)
}
