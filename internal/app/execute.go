package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/config"
)

// commandHealthcheck is the subcommand container runtimes call to probe liveness. Distroless
// images have no shell or curl, so the binary probes itself.
const commandHealthcheck = "healthcheck"

// healthcheckTimeout bounds the liveness probe; container runtimes apply their own limit too.
const healthcheckTimeout = 3 * time.Second

// Execute runs the command in arguments, which exclude the program name. With no arguments
// it serves the API; "healthcheck" checks that a server started with the same environment
// answers its liveness probe.
func Execute(
	ctx context.Context,
	arguments []string,
	lookupEnvironment config.LookupEnvFunc,
	output io.Writer,
) error {
	if len(arguments) == 0 {
		return Run(ctx, lookupEnvironment, output)
	}
	if arguments[0] != commandHealthcheck {
		return fmt.Errorf("unknown command %q; run with no arguments, or %q",
			arguments[0], commandHealthcheck)
	}
	return Healthcheck(ctx, lookupEnvironment, &http.Client{Timeout: healthcheckTimeout})
}

// Healthcheck returns nil when the server answers GET /livez with 200, on ADMIN_HTTP_ADDRESS
// when it is set and HTTP_ADDRESS otherwise.
func Healthcheck(
	ctx context.Context, lookupEnvironment config.LookupEnvFunc, client *http.Client,
) error {
	serviceConfig, err := config.Load(lookupEnvironment)
	if err != nil {
		return err
	}
	// /livez moves to the admin listener when there is one.
	listenAddress := serviceConfig.HTTPAddress
	if serviceConfig.AdminHTTPAddress != "" {
		listenAddress = serviceConfig.AdminHTTPAddress
	}
	address, err := loopbackAddress(listenAddress)
	if err != nil {
		return err
	}

	request, err := http.NewRequestWithContext(
		ctx, http.MethodGet, "http://"+address+"/livez", http.NoBody)
	if err != nil {
		return fmt.Errorf("build liveness request: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("liveness probe: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("liveness probe: status %d", response.StatusCode)
	}
	return nil
}

// loopbackAddress turns a listen address into one the same host can dial: a wildcard or
// empty host becomes 127.0.0.1.
func loopbackAddress(listenAddress string) (string, error) {
	host, port, err := net.SplitHostPort(listenAddress)
	if err != nil {
		return "", fmt.Errorf("%s %q: %w", config.EnvHTTPAddress, listenAddress, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port), nil
}
