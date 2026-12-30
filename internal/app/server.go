// Package app wires the service together and runs it until its context is cancelled.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/config"
)

// maxRequestHeaderBytes caps request headers. The service needs only a few small headers;
// net/http's default of 1 MiB lets each request carry far more data into logs and spans.
const maxRequestHeaderBytes = 16 << 10

// Drainer is told when shutdown begins, so readiness can report the service is going away.
type Drainer interface {
	StartDraining()
}

// Server runs an HTTP handler on a listener and shuts it down gracefully.
type Server struct {
	httpServer      *http.Server
	shutdownTimeout time.Duration
	drainer         Drainer
}

// NewServer builds a Server for handler with the timeouts from serviceConfig. Every timeout
// is set explicitly because the net/http zero values mean "wait forever". net/http's own
// errors, such as TLS handshake or header parsing failures, go to logger at Warn.
func NewServer(
	serviceConfig config.Config, handler http.Handler, drainer Drainer, logger *slog.Logger,
) *Server {
	return &Server{
		httpServer: &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: serviceConfig.HTTPReadHeaderTimeout,
			ReadTimeout:       serviceConfig.HTTPReadTimeout,
			WriteTimeout:      serviceConfig.HTTPWriteTimeout,
			IdleTimeout:       serviceConfig.HTTPIdleTimeout,
			MaxHeaderBytes:    maxRequestHeaderBytes,
			ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		},
		shutdownTimeout: serviceConfig.ShutdownTimeout,
		drainer:         drainer,
	}
}

// Serve accepts connections on listener until ctx is cancelled, then marks the service as
// draining, stops accepting new connections, and waits up to the shutdown timeout for
// in-flight requests to finish. It returns nil after a clean shutdown.
func (server *Server) Serve(ctx context.Context, listener net.Listener) error {
	// Buffered so the serving goroutine can always deliver its result and exit, even when
	// Serve has already returned because of shutdown.
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- server.httpServer.Serve(listener)
	}()

	select {
	case err := <-serveResult:
		// http.Server.Serve only returns early on a listener failure.
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	server.drainer.StartDraining()

	// The parent context is already cancelled, so shutdown gets a fresh deadline that keeps
	// the parent's values but not its cancellation.
	shutdownContext, cancelShutdown := context.WithTimeout(
		context.WithoutCancel(ctx), server.shutdownTimeout)
	defer cancelShutdown()

	if err := server.httpServer.Shutdown(shutdownContext); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
