package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/eko/gocache/lib/v4/store"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/ezavgorodniy/weather-api/internal/cache"
	"github.com/ezavgorodniy/weather-api/internal/config"
	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/httpapi"
	"github.com/ezavgorodniy/weather-api/internal/lookuplog"
	"github.com/ezavgorodniy/weather-api/internal/observability"
	"github.com/ezavgorodniy/weather-api/internal/provider/openmeteo"
	"github.com/ezavgorodniy/weather-api/internal/retry"
	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// serviceName identifies the service in telemetry.
const serviceName = "weather-api"

// Connection-pool settings for upstream calls. Every lookup goes to the same two hosts, so
// keeping a few idle connections per host avoids a TLS handshake on most requests.
const (
	upstreamMaxIdleConnections        = 20
	upstreamMaxIdleConnectionsPerHost = 10
	// upstreamMaxConnectionsPerHost caps outbound connections, so a burst of lookups cannot
	// open an unbounded number of them to Open-Meteo.
	upstreamMaxConnectionsPerHost = 50
	upstreamIdleConnectionTimeout = 90 * time.Second
	upstreamTLSHandshakeTimeout   = 5 * time.Second
)

// spanExporterFactory creates the exporter that ships spans to endpointURL.
type spanExporterFactory func(
	ctx context.Context, endpointURL string) (sdktrace.SpanExporter, error)

// instrumentsFactory creates the domain metrics.
type instrumentsFactory func(
	meter metric.Meter,
	tracer trace.Tracer,
	logger *slog.Logger,
	healthReporter observability.HealthReporter,
) (*observability.Instruments, error)

// upstreamMetricsFactory creates the metrics of upstream calls and requests.
type upstreamMetricsFactory func(meter metric.Meter) (*observability.UpstreamMetrics, error)

// cacheStoreFactory creates the store the caches share, and a function that releases it.
type cacheStoreFactory func(maxEntries int) (store.StoreInterface, func(), error)

// lookupLogOpener connects to the lookup log database.
type lookupLogOpener func(
	ctx context.Context, options lookuplog.OpenOptions,
) (*sql.DB, func() error, error)

// lookupLogMigrator applies the lookup log migrations.
type lookupLogMigrator func(ctx context.Context, database *sql.DB, files fs.FS) error

// runDependencies are the collaborators Run creates for production and tests replace.
type runDependencies struct {
	openLookupLog      lookupLogOpener
	migrateLookupLog   lookupLogMigrator
	newCacheStore      cacheStoreFactory
	metricsRegistry    observability.MetricsRegistry
	newSpanExporter    spanExporterFactory
	newInstruments     instrumentsFactory
	newUpstreamMetrics upstreamMetricsFactory
}

// Run loads configuration from environment, starts the HTTP server, and blocks
// until ctx is cancelled and the server has shut down. JSON logs go to output.
func Run(ctx context.Context, environment config.Environment, output io.Writer) error {
	return run(ctx, environment, output, runDependencies{
		metricsRegistry:    prometheus.NewRegistry(),
		newSpanExporter:    newOTLPSpanExporter,
		newInstruments:     observability.NewInstruments,
		newUpstreamMetrics: observability.NewUpstreamMetrics,
		newCacheStore:      cache.NewMemoryStore,
		openLookupLog:      lookuplog.Open,
		migrateLookupLog:   lookuplog.Migrate,
	})
}

// newOTLPSpanExporter ships spans over OTLP/HTTP. Other OTEL_EXPORTER_OTLP_* variables, such
// as headers and compression, are read by the exporter itself.
func newOTLPSpanExporter(
	ctx context.Context, endpointURL string,
) (sdktrace.SpanExporter, error) {
	return otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpointURL))
}

func run(
	ctx context.Context,
	environment config.Environment,
	output io.Writer,
	dependencies runDependencies,
) (runErr error) {
	serviceConfig, err := config.Load(environment)
	if err != nil {
		return err
	}
	logger := observability.NewLogger(output, serviceConfig.LogLevel)

	telemetry, err := newTelemetry(ctx, serviceConfig, dependencies)
	if err != nil {
		return err
	}
	defer func() {
		// Runs after the server has stopped, so the final spans and metrics are flushed.
		shutdownContext, cancelShutdown := context.WithTimeout(
			context.WithoutCancel(ctx), serviceConfig.ShutdownTimeout)
		defer cancelShutdown()
		if err := telemetry.Shutdown(shutdownContext); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("telemetry shutdown: %w", err))
		}
	}()

	// Created before the health checker, because probes are upstream requests too.
	upstreamMetrics, err := dependencies.newUpstreamMetrics(telemetry.Meter())
	if err != nil {
		return err
	}
	readiness := &httpapi.Readiness{}
	healthChecker := newHealthChecker(serviceConfig, logger, upstreamMetrics)
	handler, closeHandler, err := newHandler(ctx, handlerParts{
		upstreamMetrics:  upstreamMetrics,
		serviceConfig:    serviceConfig,
		telemetry:        telemetry,
		readiness:        readiness,
		healthChecker:    healthChecker,
		logger:           logger,
		newInstruments:   dependencies.newInstruments,
		newCacheStore:    dependencies.newCacheStore,
		openLookupLog:    dependencies.openLookupLog,
		migrateLookupLog: dependencies.migrateLookupLog,
	})
	if err != nil {
		return err
	}
	// Runs after the servers have stopped, so no request is using the caches or the log.
	defer closeHandler()

	listeners, err := listen(ctx, serviceConfig, handler)
	if err != nil {
		return err
	}
	listeningAttributes := []any{slog.String("address", listeners[0].listener.Addr().String())}
	if len(listeners) > 1 {
		listeningAttributes = append(listeningAttributes,
			slog.String("admin_address", listeners[1].listener.Addr().String()))
	}
	logger.InfoContext(ctx, "listening", listeningAttributes...)

	// Probing runs for as long as the server does, and has stopped before telemetry shuts
	// down so its last results are not lost.
	checkerContext, stopChecker := context.WithCancel(ctx)
	checkerStopped := make(chan struct{})
	go func() {
		defer close(checkerStopped)
		healthChecker.Run(checkerContext)
	}()
	defer func() {
		stopChecker()
		<-checkerStopped
	}()

	serveErr := serveAll(ctx, serviceConfig, listeners, readiness, logger)
	logger.InfoContext(ctx, "stopped")
	return serveErr
}

// boundListener is a listener and the handler to serve on it.
type boundListener struct {
	listener net.Listener
	handler  http.Handler
}

// listen opens the main listener and, when ADMIN_HTTP_ADDRESS is set, the admin listener. The
// two share one router: the main listener stops serving metrics and probes, and the admin
// listener serves only those.
func listen(
	ctx context.Context, serviceConfig config.Config, handler http.Handler,
) ([]boundListener, error) {
	var listenConfig net.ListenConfig
	mainListener, err := listenConfig.Listen(ctx, "tcp", serviceConfig.HTTPAddress)
	if err != nil {
		return nil, fmt.Errorf("listen on %q: %w", serviceConfig.HTTPAddress, err)
	}
	if serviceConfig.AdminHTTPAddress == "" {
		return []boundListener{{listener: mainListener, handler: handler}}, nil
	}

	adminListener, err := listenConfig.Listen(ctx, "tcp", serviceConfig.AdminHTTPAddress)
	if err != nil {
		_ = mainListener.Close()
		return nil, fmt.Errorf("listen on %q: %w", serviceConfig.AdminHTTPAddress, err)
	}
	operationalPaths := httpapi.OperationalPaths()
	return []boundListener{
		{listener: mainListener, handler: httpapi.ExceptPaths(handler, operationalPaths)},
		{listener: adminListener, handler: httpapi.OnlyPaths(handler, operationalPaths)},
	}, nil
}

// serveAll serves every listener until ctx is cancelled or one of them fails, then shuts all
// of them down, so the process never keeps running with only part of its listeners. A server
// returns nil only after a clean shutdown, so errgroup cancels the others on the first failure
// and reports that failure.
func serveAll(
	ctx context.Context,
	serviceConfig config.Config,
	listeners []boundListener,
	readiness *httpapi.Readiness,
	logger *slog.Logger,
) error {
	serveGroup, serveContext := errgroup.WithContext(ctx)
	for _, bound := range listeners {
		server := NewServer(serviceConfig, bound.handler, readiness, logger)
		serveGroup.Go(func() error {
			return server.Serve(serveContext, bound.listener)
		})
	}
	return serveGroup.Wait()
}

// newTelemetry builds the metric and trace pipelines, exporting spans only when an OTLP
// endpoint is configured.
func newTelemetry(
	ctx context.Context, serviceConfig config.Config, dependencies runDependencies,
) (*observability.Telemetry, error) {
	var spanExporter sdktrace.SpanExporter
	if serviceConfig.OTLPTracesEndpoint != "" {
		exporter, err := dependencies.newSpanExporter(ctx, serviceConfig.OTLPTracesEndpoint)
		if err != nil {
			return nil, fmt.Errorf("span exporter: %w", err)
		}
		spanExporter = exporter
	}

	return observability.NewTelemetry(observability.TelemetryOptions{
		ServiceName:  serviceName,
		Registry:     dependencies.metricsRegistry,
		SpanExporter: spanExporter,
	})
}

// handlerParts are the inputs newHandler assembles into the HTTP handler.
type handlerParts struct {
	upstreamMetrics  *observability.UpstreamMetrics
	serviceConfig    config.Config
	telemetry        *observability.Telemetry
	readiness        *httpapi.Readiness
	healthChecker    *health.Checker
	logger           *slog.Logger
	newInstruments   instrumentsFactory
	newCacheStore    cacheStoreFactory
	openLookupLog    lookupLogOpener
	migrateLookupLog lookupLogMigrator
}

// newHandler builds the dependency graph behind the HTTP routes and wraps it in middleware.
// Request order: tracing span, request ID, security headers, access log, panic recovery,
// route tracking, mux.
func newHandler(ctx context.Context, parts handlerParts) (http.Handler, func(), error) {
	instruments, err := parts.newInstruments(parts.telemetry.Meter(), parts.telemetry.Tracer(),
		parts.logger, parts.healthChecker)
	if err != nil {
		return nil, nil, err
	}
	// Started before the caches, so a database failure at startup leaves nothing to stop.
	lookupLogMiddleware, stopLookupLog, err := startLookupLog(ctx, parts, instruments)
	if err != nil {
		return nil, nil, err
	}

	// Retry wraps the instrumented transport so every attempt gets its own client span,
	// metric sample, log line, and request count. Logging sits inside the span so it carries
	// the trace ID.
	instrumentedTransport := parts.telemetry.InstrumentTransport(
		observability.NewLoggingTransport(
			parts.upstreamMetrics.CountRequests(newUpstreamTransport(), observability.PurposeLookup),
			parts.logger))
	retryingTransport := retry.NewTransport(instrumentedTransport, retry.Policy{
		MaxAttempts:    parts.serviceConfig.UpstreamMaxAttempts,
		AttemptTimeout: parts.serviceConfig.UpstreamAttemptTimeout,
		BaseDelay:      parts.serviceConfig.UpstreamRetryBaseDelay,
		MaxDelay:       parts.serviceConfig.UpstreamRetryMaxDelay,
	}, instruments.RecordRetry)

	openMeteoClient := openmeteo.NewClient(
		// The timeout bounds the whole call, retries and backoff included.
		newUpstreamClient(parts.serviceConfig.UpstreamTimeout, retryingTransport),
		parts.serviceConfig.GeocodingURL,
		parts.serviceConfig.ForecastURL,
		parts.upstreamMetrics.CallRecorder(observability.PurposeLookup),
	)
	cacheStore, closeCacheStore, err := parts.newCacheStore(parts.serviceConfig.CacheMaxEntries)
	if err != nil {
		stopLookupLog()
		return nil, nil, err
	}
	// The caches sit between the domain service and the provider, so the lookup span and
	// metrics cover cached answers too, and upstream calls happen only on a miss.
	cachingGeocoder := cache.NewCachingGeocoder(openMeteoClient, cacheStore,
		parts.serviceConfig.CacheGeocodingTTL, parts.serviceConfig.CacheNotFoundTTL,
		instruments.RecordCacheLookup)
	cachingFetcher := cache.NewCachingConditionsFetcher(openMeteoClient, cacheStore,
		parts.serviceConfig.CacheForecastTTL, instruments.RecordCacheLookup)
	closeHandler := func() {
		_ = cachingGeocoder.Close()
		_ = cachingFetcher.Close()
		closeCacheStore()
		stopLookupLog()
	}
	weatherService := weather.NewService(cachingGeocoder, cachingFetcher)
	instrumentedLooker := instruments.InstrumentLooker(weatherService)

	router := httpapi.NewRouter(httpapi.Dependencies{
		WeatherLooker:  instrumentedLooker,
		Readiness:      parts.readiness,
		Health:         parts.healthChecker,
		MetricsHandler: parts.telemetry.MetricsHandler(),
		Logger:         parts.logger,
	})
	// The lookup log sits inside the request ID and trace, which it records, and outside
	// panic recovery, so it sees the final status.
	middlewares := []func(http.Handler) http.Handler{
		observability.RequestID,
		httpapi.SecurityHeaders,
		observability.AccessLog(parts.logger),
	}
	if lookupLogMiddleware != nil {
		middlewares = append(middlewares, lookupLogMiddleware)
	}
	middlewares = append(middlewares, httpapi.Recover(parts.logger))
	return parts.telemetry.InstrumentServer(serviceName, router, middlewares...),
		closeHandler, nil
}

// startLookupLog connects to MySQL, applies migrations, and starts the queue that logs
// weather lookup responses, when MYSQL_DSN is set. It returns the middleware that feeds the
// queue and a function that drains it and closes the database; with logging off, the
// middleware is nil and stopping does nothing.
//
// It logs whether the service runs with a database: a warning without one, because lookups
// then go unrecorded, and an error before failing startup when the database is unusable.
func startLookupLog(
	ctx context.Context, parts handlerParts, instruments *observability.Instruments,
) (middleware func(http.Handler) http.Handler, stop func(), err error) {
	serviceConfig := parts.serviceConfig
	if serviceConfig.MySQL == nil {
		parts.logger.WarnContext(ctx, "running without database; lookups are not recorded",
			slog.String("reason", config.EnvMySQLDSN+" is unset"))
		return nil, func() {}, nil
	}
	// Only the address and database name: the DSN holds a password.
	databaseAttributes := []any{
		slog.String("database_address", serviceConfig.MySQL.Addr),
		slog.String("database_name", serviceConfig.MySQL.DBName),
	}
	failStartup := func(err error) error {
		parts.logger.ErrorContext(ctx, "database unavailable; not starting",
			append(databaseAttributes, slog.String("error", err.Error()))...)
		return fmt.Errorf("lookup log: %w", err)
	}

	database, closeDatabase, err := parts.openLookupLog(ctx, lookuplog.OpenOptions{
		Config:             serviceConfig.MySQL,
		MaxOpenConnections: serviceConfig.MySQLMaxOpenConnections,
		TracerProvider:     parts.telemetry.TracerProvider(),
		MeterProvider:      parts.telemetry.MeterProvider(),
	})
	if err != nil {
		return nil, nil, failStartup(err)
	}
	if serviceConfig.MySQLMigrate {
		if err := parts.migrateLookupLog(ctx, database, lookuplog.MigrationFiles); err != nil {
			_ = closeDatabase()
			return nil, nil, failStartup(err)
		}
	}
	parts.logger.InfoContext(ctx, "running with database; lookups are recorded",
		append(databaseAttributes, slog.Bool("migrated", serviceConfig.MySQLMigrate))...)

	queue := lookuplog.NewQueue(lookuplog.NewMySQLStore(lookuplog.NewQueries(database)),
		serviceConfig.LookupLogQueueSize, serviceConfig.LookupLogWriteTimeout,
		instruments.RecordLookupLog, parts.logger)
	go queue.Run()

	stop = func() {
		closeContext, cancel := context.WithTimeout(
			context.WithoutCancel(ctx), serviceConfig.ShutdownTimeout)
		defer cancel()
		if err := queue.Close(closeContext); err != nil {
			parts.logger.WarnContext(closeContext, "lookup log entries lost at shutdown",
				slog.String("error", err.Error()))
		}
		if err := closeDatabase(); err != nil {
			parts.logger.WarnContext(closeContext, "lookup log database close failed",
				slog.String("error", err.Error()))
		}
	}
	middleware = lookuplog.Middleware(queue, httpapi.RouteWeather, httpapi.LocationPathValue,
		observability.RequestIDFromContext)
	return middleware, stop, nil
}

// Dependency names in health reports and the dependency_up metric.
const (
	dependencyGeocoding = "open_meteo_geocoding"
	dependencyForecast  = "open_meteo_forecast"
)

// newHealthChecker probes both Open-Meteo endpoints through a client of its own, with no
// retries, so health reflects what the upstream is doing rather than what retries hide. Its
// calls and requests are counted apart from lookups.
func newHealthChecker(
	serviceConfig config.Config, logger *slog.Logger, upstreamMetrics *observability.UpstreamMetrics,
) *health.Checker {
	probeTransport := upstreamMetrics.CountRequests(
		newUpstreamTransport(), observability.PurposeHealthProbe)
	probeClient := openmeteo.NewClient(
		newUpstreamClient(serviceConfig.HealthCheckTimeout, probeTransport),
		serviceConfig.GeocodingURL,
		serviceConfig.ForecastURL,
		upstreamMetrics.CallRecorder(observability.PurposeHealthProbe),
	)
	return health.NewChecker([]health.Check{
		{Name: dependencyGeocoding, Probe: probeClient.CheckGeocoding},
		{Name: dependencyForecast, Probe: probeClient.CheckForecast},
	}, health.Options{
		Interval:         serviceConfig.HealthCheckInterval,
		Timeout:          serviceConfig.HealthCheckTimeout,
		FailureThreshold: serviceConfig.HealthCheckThreshold,
		OnTransition:     observability.LogHealthTransition(logger),
	})
}

// newUpstreamClient returns a client for Open-Meteo that does not follow redirects. The API
// never redirects, so a redirect means a compromised or misconfigured upstream, and following
// it could send the service to an internal address. The 3xx response is returned instead,
// and the provider reports it as an upstream failure.
func newUpstreamClient(timeout time.Duration, transport http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// newUpstreamTransport returns the connection-level transport for upstream calls. It is
// built explicitly rather than cloned from http.DefaultTransport so that no other package can
// change its behavior.
func newUpstreamTransport() *http.Transport {
	return &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        upstreamMaxIdleConnections,
		MaxIdleConnsPerHost: upstreamMaxIdleConnectionsPerHost,
		MaxConnsPerHost:     upstreamMaxConnectionsPerHost,
		IdleConnTimeout:     upstreamIdleConnectionTimeout,
		TLSHandshakeTimeout: upstreamTLSHandshakeTimeout,
	}
}
