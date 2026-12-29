package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/config"
	"github.com/ezavgorodniy/weather-api/internal/httpapi"
	"github.com/ezavgorodniy/weather-api/internal/provider/openmeteo"
	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// Connection-pool settings for upstream calls. Every lookup goes to the same two hosts, so
// keeping a few idle connections per host avoids a TLS handshake on most requests.
const (
	upstreamMaxIdleConnections        = 20
	upstreamMaxIdleConnectionsPerHost = 10
	upstreamIdleConnectionTimeout     = 90 * time.Second
	upstreamTLSHandshakeTimeout       = 5 * time.Second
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

	return NewServer(serviceConfig, newRouter(serviceConfig)).Serve(ctx, listener)
}

// newRouter builds the dependency graph behind the HTTP routes.
func newRouter(serviceConfig config.Config) http.Handler {
	openMeteoClient := openmeteo.NewClient(
		newUpstreamHTTPClient(serviceConfig.UpstreamTimeout),
		serviceConfig.GeocodingURL,
		serviceConfig.ForecastURL,
	)
	weatherService := weather.NewService(openMeteoClient, openMeteoClient)
	return httpapi.NewRouter(weatherService)
}

// newUpstreamHTTPClient returns a client whose Timeout bounds each upstream call end to end.
// The transport is built explicitly rather than cloned from http.DefaultTransport so that
// no other package can change its behavior.
func newUpstreamHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        upstreamMaxIdleConnections,
			MaxIdleConnsPerHost: upstreamMaxIdleConnectionsPerHost,
			IdleConnTimeout:     upstreamIdleConnectionTimeout,
			TLSHandshakeTimeout: upstreamTLSHandshakeTimeout,
		},
	}
}
