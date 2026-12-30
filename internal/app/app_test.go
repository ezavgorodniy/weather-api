package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/eko/gocache/lib/v4/store"
	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/ezavgorodniy/weather-api/internal/cache"
	"github.com/ezavgorodniy/weather-api/internal/config"
	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/httpapi"
	"github.com/ezavgorodniy/weather-api/internal/lookuplog"
	"github.com/ezavgorodniy/weather-api/internal/observability"
)

// testWaitTimeout bounds every wait in these tests so a regression fails instead of hanging.
const testWaitTimeout = 5 * time.Second

// synchronizedBuffer is a bytes.Buffer safe for the server goroutine to write while the test
// reads it.
type synchronizedBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (synchronized *synchronizedBuffer) Write(data []byte) (int, error) {
	synchronized.mutex.Lock()
	defer synchronized.mutex.Unlock()
	return synchronized.buffer.Write(data)
}

func (synchronized *synchronizedBuffer) String() string {
	synchronized.mutex.Lock()
	defer synchronized.mutex.Unlock()
	return synchronized.buffer.String()
}

// recordingSpanExporter keeps span names and fails Shutdown with shutdownErr. Unlike
// tracetest.InMemoryExporter it keeps its spans after Shutdown.
type recordingSpanExporter struct {
	mutex       sync.Mutex
	spanNames   []string
	shutdownErr error
}

func (exporter *recordingSpanExporter) ExportSpans(
	_ context.Context, spans []sdktrace.ReadOnlySpan,
) error {
	exporter.mutex.Lock()
	defer exporter.mutex.Unlock()
	for _, span := range spans {
		exporter.spanNames = append(exporter.spanNames, span.Name())
	}
	return nil
}

func (exporter *recordingSpanExporter) Shutdown(context.Context) error {
	return exporter.shutdownErr
}

func (exporter *recordingSpanExporter) names() []string {
	exporter.mutex.Lock()
	defer exporter.mutex.Unlock()
	return slices.Clone(exporter.spanNames)
}

// recordingDrainer records whether StartDraining was called.
type recordingDrainer struct {
	drained atomic.Bool
}

func (drainer *recordingDrainer) StartDraining() {
	drainer.drained.Store(true)
}

func fakeEnvironment(values map[string]string) config.Environment {
	return config.Environment(values)
}

// testDependencies returns production-like dependencies that export spans to exporter.
func testDependencies(exporter sdktrace.SpanExporter) runDependencies {
	return runDependencies{
		metricsRegistry: prometheus.NewRegistry(),
		newSpanExporter: func(context.Context, string) (sdktrace.SpanExporter, error) {
			return exporter, nil
		},
		newInstruments:     observability.NewInstruments,
		newUpstreamMetrics: observability.NewUpstreamMetrics,
		newCacheStore:      cache.NewMemoryStore,
		openLookupLog:      lookuplog.Open,
		migrateLookupLog:   lookuplog.Migrate,
	}
}

func testConfig(shutdownTimeout time.Duration) config.Config {
	return config.Config{
		HTTPReadHeaderTimeout: time.Second,
		HTTPReadTimeout:       time.Second,
		HTTPWriteTimeout:      time.Second,
		HTTPIdleTimeout:       time.Second,
		ShutdownTimeout:       shutdownTimeout,
	}
}

func listenOnLoopback(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	return listener
}

// runningService is a service started by startService.
type runningService struct {
	output  *synchronizedBuffer
	baseURL string
	cancel  context.CancelFunc
	result  chan error
}

// startService runs the service in the background with environment and dependencies, and
// waits until it reports its listening address.
func startService(
	t *testing.T, environment map[string]string, dependencies runDependencies,
) *runningService {
	t.Helper()
	environment[config.EnvHTTPAddress] = "127.0.0.1:0"

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	output := &synchronizedBuffer{}
	service := &runningService{cancel: cancel, result: make(chan error, 1)}
	go func() {
		service.result <- run(ctx, fakeEnvironment(environment), output, dependencies)
	}()

	deadline := time.Now().Add(testWaitTimeout)
	for time.Now().Before(deadline) {
		if address, found := listeningAddress(output.String()); found {
			service.baseURL = "http://" + address
			service.output = output
			return service
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("service never reported its address; output = %q", output.String())
	return nil
}

// listeningAddress finds the main address in the service's "listening" log record.
func listeningAddress(logOutput string) (string, bool) {
	record, found := listeningRecord(logOutput)
	return record.Address, found
}

// listeningRecordFields are the fields of the "listening" log record.
type listeningRecordFields struct {
	Message      string `json:"msg"`
	Address      string `json:"address"`
	AdminAddress string `json:"admin_address"`
}

// listeningRecord finds the service's "listening" log record.
func listeningRecord(logOutput string) (listeningRecordFields, bool) {
	for _, line := range strings.Split(logOutput, "\n") {
		var record listeningRecordFields
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == "listening" {
			return record, true
		}
	}
	return listeningRecordFields{}, false
}

// stop cancels the service and returns the error run produced.
func (service *runningService) stop(t *testing.T) error {
	t.Helper()
	// The test client may hold a dialed connection that never carried a request.
	// http.Server.Shutdown waits up to five seconds for such a connection, as long as this
	// test waits, so close it as a client leaving would.
	http.DefaultClient.CloseIdleConnections()
	service.cancel()
	select {
	case err := <-service.result:
		return err
	case <-time.After(testWaitTimeout):
		t.Fatal("service did not stop after cancel")
		return nil
	}
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return response.StatusCode, string(body)
}

func newFakeOpenMeteo(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(
		func(responseWriter http.ResponseWriter, request *http.Request) {
			switch request.URL.Path {
			case "/search":
				_, _ = responseWriter.Write([]byte(`{"results":[{"name":"London",` +
					`"country":"United Kingdom","latitude":51.5,"longitude":-0.12}]}`))
			case "/forecast":
				_, _ = responseWriter.Write([]byte(`{"current":{"time":1798583400,` +
					`"temperature_2m":11.0,"weather_code":3}}`))
			default:
				http.NotFound(responseWriter, request)
			}
		}))
	t.Cleanup(server.Close)
	return server
}

func TestRunServesEveryEndpoint(t *testing.T) {
	fakeOpenMeteo := newFakeOpenMeteo(t)
	spanExporter := &recordingSpanExporter{}
	service := startService(t, map[string]string{
		config.EnvGeocodingURL:       fakeOpenMeteo.URL + "/search",
		config.EnvForecastURL:        fakeOpenMeteo.URL + "/forecast",
		config.EnvOTLPTracesEndpoint: "http://collector.invalid/v1/traces",
	}, testDependencies(spanExporter))

	if statusCode, _ := get(t, service.baseURL+"/livez"); statusCode != http.StatusOK {
		t.Errorf("GET /livez status = %d, want 200", statusCode)
	}
	assertSecurityHeaders(t, service.baseURL+"/livez")
	// The first probe round runs in the background right after startup.
	waitForStatus(t, service.baseURL+"/ready", http.StatusOK)
	statusCode, healthBody := get(t, service.baseURL+"/health")
	if statusCode != http.StatusOK || !strings.Contains(healthBody, `"open_meteo_forecast"`) {
		t.Errorf("GET /health = %d %s, want 200 listing open_meteo_forecast",
			statusCode, healthBody)
	}

	statusCode, body := get(t, service.baseURL+"/weather/London")
	var weatherBody struct {
		Location struct {
			Name string `json:"name"`
		} `json:"location"`
		Current struct {
			TemperatureCelsius float64 `json:"temperature_celsius"`
			Description        string  `json:"description"`
		} `json:"current"`
	}
	if err := json.Unmarshal([]byte(body), &weatherBody); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if statusCode != http.StatusOK || weatherBody.Location.Name != "London" ||
		weatherBody.Current.TemperatureCelsius != 11 || weatherBody.Current.Description != "Overcast" {
		t.Errorf("GET /weather/London = %d %s; want 200 with London at 11°C, Overcast",
			statusCode, body)
	}

	assertWeatherRequestLogged(t, service)

	_, metrics := get(t, service.baseURL+"/metrics")
	for _, wantMetric := range []string{
		`weather_lookups_total{outcome="success"`,
		`http_server_request_duration_seconds_count{`,
		`http_route="/weather/{location}"`,
		`http_client_request_duration_seconds_count{`,
		`go_goroutines`,
		`dependency_up{dependency="open_meteo_geocoding"} 1`,
		`weather_cache_lookups_total{cache="geocoding",result="hit"} 1`,
		`weather_cache_lookups_total{cache="geocoding",result="miss"} 1`,
		`weather_cache_lookups_total{cache="forecast",result="hit"} 1`,
		// One call and one request per endpoint for lookups; the cache answered the rest.
		`upstream_calls_total{endpoint="geocoding",outcome="success",purpose="lookup"} 1`,
		`upstream_calls_total{endpoint="forecast",outcome="success",purpose="lookup"} 1`,
		`upstream_requests_total{purpose="lookup",result="success",server_address="127.0.0.1"} 2`,
		// Probes are counted apart, because they cost requests too.
		`upstream_calls_total{endpoint="forecast",outcome="success",purpose="health_probe"}`,
		`upstream_requests_total{purpose="health_probe",result="success",`,
		`upstream_call_duration_seconds_count{endpoint="geocoding",outcome="success",`,
	} {
		if !strings.Contains(metrics, wantMetric) {
			t.Errorf("/metrics does not contain %q", wantMetric)
		}
	}

	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v, want nil after cancel", err)
	}
	spanNames := spanExporter.names()
	for _, wantSpan := range []string{"GET /weather/{location}", "weather.Lookup"} {
		if !slices.Contains(spanNames, wantSpan) {
			t.Errorf("exported spans %v do not include %q", spanNames, wantSpan)
		}
	}
	// One client span per upstream call (geocoding, then forecast). The test looks London up
	// twice, but the second lookup is answered from the cache, so only the first goes upstream.
	const (
		upstreamCallsPerLookup = 2
		lookupsMade            = 1
	)
	clientSpanCount := 0
	for _, spanName := range spanNames {
		if spanName == http.MethodGet {
			clientSpanCount++
		}
	}
	if clientSpanCount != upstreamCallsPerLookup*lookupsMade {
		t.Errorf("exported %d client spans in %v, want %d",
			clientSpanCount, spanNames, upstreamCallsPerLookup*lookupsMade)
	}
}

// assertWeatherRequestLogged checks a request ID is echoed and that its access log line
// carries the route and the correlation IDs.
func assertWeatherRequestLogged(t *testing.T, service *runningService) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, service.baseURL+"/weather/London", http.NoBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("X-Request-ID", "e2e-request-42")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /weather/London: %v", err)
	}
	_ = response.Body.Close()
	if echoed := response.Header.Get("X-Request-ID"); echoed != "e2e-request-42" {
		t.Errorf("X-Request-ID = %q, want the caller's ID echoed", echoed)
	}

	for _, line := range strings.Split(service.output.String(), "\n") {
		var record struct {
			Message   string `json:"msg"`
			Route     string `json:"route"`
			Status    int    `json:"status"`
			RequestID string `json:"request_id"`
			TraceID   string `json:"trace_id"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.RequestID != "e2e-request-42" ||
			record.Message != "request" {
			continue
		}
		if record.Route != "GET /weather/{location}" || record.Status != http.StatusOK ||
			record.TraceID == "" {
			t.Errorf("access log = %s, want route, status 200, and a trace ID", line)
		}
		return
	}
	t.Errorf("no access log line for request e2e-request-42 in %q", service.output.String())
}

// assertSecurityHeaders checks that a response from the full middleware stack carries the
// security headers.
func assertSecurityHeaders(t *testing.T, url string) {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	_ = response.Body.Close()
	if response.Header.Get("X-Content-Type-Options") != "nosniff" ||
		response.Header.Get("Content-Security-Policy") == "" {
		t.Errorf("headers = %v, want nosniff and a Content-Security-Policy", response.Header)
	}
}

// waitForStatus polls url until it answers wantStatusCode.
func waitForStatus(t *testing.T, url string, wantStatusCode int) {
	t.Helper()
	deadline := time.Now().Add(testWaitTimeout)
	for {
		statusCode, body := get(t, url)
		if statusCode == wantStatusCode {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s = %d %s, want %d", url, statusCode, body, wantStatusCode)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunReportsUnreachableUpstreamAsUnhealthy(t *testing.T) {
	unreachable := listenOnLoopback(t)
	unreachableURL := "http://" + unreachable.Addr().String()
	_ = unreachable.Close()

	service := startService(t, map[string]string{
		config.EnvGeocodingURL:         unreachableURL + "/search",
		config.EnvForecastURL:          unreachableURL + "/forecast",
		config.EnvHealthCheckThreshold: "1",
	}, testDependencies(nil))

	waitForStatus(t, service.baseURL+"/health", http.StatusServiceUnavailable)
	if statusCode, _ := get(t, service.baseURL+"/ready"); statusCode != http.StatusServiceUnavailable {
		t.Errorf("GET /ready status = %d, want 503 while upstream is down", statusCode)
	}
	if statusCode, _ := get(t, service.baseURL+"/livez"); statusCode != http.StatusOK {
		t.Errorf("GET /livez status = %d, want 200: liveness ignores upstream", statusCode)
	}
	if !strings.Contains(service.output.String(), "dependency health changed") {
		t.Error("the transition to down was not logged")
	}
	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v, want nil", err)
	}
}

func TestRunWithoutTraceEndpointDoesNotCreateExporter(t *testing.T) {
	dependencies := testDependencies(nil)
	dependencies.newSpanExporter = func(context.Context, string) (sdktrace.SpanExporter, error) {
		t.Error("span exporter created although no endpoint is configured")
		return nil, nil
	}
	service := startService(t, map[string]string{}, dependencies)
	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v, want nil", err)
	}
}

func TestRunReportsTelemetryShutdownFailure(t *testing.T) {
	spanExporter := &recordingSpanExporter{shutdownErr: errors.New("collector unreachable")}
	service := startService(t, map[string]string{
		config.EnvOTLPTracesEndpoint: "http://collector.invalid/v1/traces",
	}, testDependencies(spanExporter))

	err := service.stop(t)
	if err == nil || !strings.Contains(err.Error(), "telemetry shutdown") {
		t.Errorf("run() error = %v, want a telemetry shutdown error", err)
	}
}

func TestRunReportsStartupFailures(t *testing.T) {
	exporterFailure := testDependencies(nil)
	exporterFailure.newSpanExporter = func(context.Context, string) (sdktrace.SpanExporter, error) {
		return nil, errors.New("bad exporter")
	}

	registryFailure := testDependencies(nil)
	registryFailure.metricsRegistry = &refusingRegistry{Registry: prometheus.NewRegistry()}

	instrumentFailure := testDependencies(nil)
	instrumentFailure.newInstruments = func(
		metric.Meter, trace.Tracer, *slog.Logger, observability.HealthReporter,
	) (*observability.Instruments, error) {
		return nil, errors.New("bad instruments")
	}

	upstreamMetricsFailure := testDependencies(nil)
	upstreamMetricsFailure.newUpstreamMetrics = func(
		metric.Meter,
	) (*observability.UpstreamMetrics, error) {
		return nil, errors.New("bad upstream metrics")
	}

	cacheFailure := testDependencies(nil)
	cacheFailure.newCacheStore = func(int) (store.StoreInterface, func(), error) {
		return nil, nil, errors.New("bad cache store")
	}

	traceEndpoint := map[string]string{
		config.EnvOTLPTracesEndpoint: "http://collector.invalid/v1/traces",
	}
	testCases := []struct {
		name             string
		environment      map[string]string
		dependencies     runDependencies
		wantErrorContain string
	}{
		{
			name:             "invalid configuration",
			environment:      map[string]string{config.EnvShutdownTimeout: "never"},
			dependencies:     testDependencies(nil),
			wantErrorContain: config.EnvShutdownTimeout,
		},
		{
			name:             "span exporter",
			environment:      traceEndpoint,
			dependencies:     exporterFailure,
			wantErrorContain: "bad exporter",
		},
		{
			name:             "metrics registry",
			environment:      map[string]string{},
			dependencies:     registryFailure,
			wantErrorContain: "registration refused",
		},
		{
			name:             "cache store",
			environment:      map[string]string{},
			dependencies:     cacheFailure,
			wantErrorContain: "bad cache store",
		},
		{
			name:             "upstream metrics",
			environment:      map[string]string{},
			dependencies:     upstreamMetricsFailure,
			wantErrorContain: "bad upstream metrics",
		},
		{
			name:             "lookup instruments",
			environment:      map[string]string{},
			dependencies:     instrumentFailure,
			wantErrorContain: "bad instruments",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			err := run(context.Background(), fakeEnvironment(testCase.environment),
				&synchronizedBuffer{}, testCase.dependencies)
			if err == nil || !strings.Contains(err.Error(), testCase.wantErrorContain) {
				t.Errorf("run() error = %v, want it to contain %q", err, testCase.wantErrorContain)
			}
		})
	}
}

// refusingRegistry refuses every registration.
type refusingRegistry struct {
	*prometheus.Registry
}

func (*refusingRegistry) Register(prometheus.Collector) error {
	return errors.New("registration refused")
}

func TestRunReportsListenFailure(t *testing.T) {
	occupiedListener := listenOnLoopback(t)
	defer func() { _ = occupiedListener.Close() }()

	err := run(context.Background(), fakeEnvironment(map[string]string{
		config.EnvHTTPAddress: occupiedListener.Addr().String(),
	}), &synchronizedBuffer{}, testDependencies(nil))
	if err == nil || !strings.Contains(err.Error(), "listen on") {
		t.Errorf("run() error = %v, want a listen error", err)
	}
}

func TestRunStartsAndStopsWithProductionDependencies(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	// Already cancelled, so Run builds every production dependency, starts, and shuts
	// down at once.
	cancel()
	output := &synchronizedBuffer{}
	err := Run(ctx, fakeEnvironment(map[string]string{
		config.EnvHTTPAddress: "127.0.0.1:0",
	}), output)
	if err != nil {
		t.Errorf("Run() error = %v, want nil", err)
	}
	if _, found := listeningAddress(output.String()); !found {
		t.Errorf("output = %q, want a listening log record", output.String())
	}
}

func TestNewOTLPSpanExporter(t *testing.T) {
	exporter, err := newOTLPSpanExporter(context.Background(), "http://127.0.0.1:1/v1/traces")
	if err != nil {
		t.Fatalf("newOTLPSpanExporter() error = %v", err)
	}
	if err := exporter.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown() error = %v", err)
	}
}

func TestServeReportsListenerFailure(t *testing.T) {
	closedListener := listenOnLoopback(t)
	_ = closedListener.Close()

	drainer := &recordingDrainer{}
	server := NewServer(testConfig(time.Second), http.NotFoundHandler(), drainer,
		slog.New(slog.DiscardHandler))
	err := server.Serve(context.Background(), closedListener)
	if err == nil || !strings.Contains(err.Error(), "serve:") {
		t.Errorf("Serve() error = %v, want a serve error", err)
	}
	if drainer.drained.Load() {
		t.Error("drained after a listener failure; want draining only on shutdown")
	}
}

func TestServeDrainsAndReportsShutdownTimeout(t *testing.T) {
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	defer close(releaseRequest)

	blockingHandler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(requestStarted)
		<-releaseRequest
	})

	listener := listenOnLoopback(t)
	drainer := &recordingDrainer{}
	server := NewServer(testConfig(10*time.Millisecond), blockingHandler, drainer,
		slog.New(slog.DiscardHandler))

	ctx, cancel := context.WithCancel(context.Background())
	serveResult := make(chan error, 1)
	go func() { serveResult <- server.Serve(ctx, listener) }()

	go func() {
		response, err := http.Get("http://" + listener.Addr().String() + "/")
		if err == nil {
			_ = response.Body.Close()
		}
	}()

	select {
	case <-requestStarted:
	case <-time.After(testWaitTimeout):
		t.Fatal("request never reached the handler")
	}
	cancel()

	select {
	case err := <-serveResult:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Serve() error = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(testWaitTimeout):
		t.Fatal("Serve did not return after cancel")
	}
	if !drainer.drained.Load() {
		t.Error("shutdown did not start draining")
	}
}

func TestUpstreamTransportPoolsConnections(t *testing.T) {
	transport := newUpstreamTransport()
	if transport.MaxIdleConnsPerHost != upstreamMaxIdleConnectionsPerHost ||
		transport.MaxConnsPerHost != upstreamMaxConnectionsPerHost ||
		transport.TLSHandshakeTimeout != upstreamTLSHandshakeTimeout {
		t.Errorf("transport = %+v, want the upstream pool settings", transport)
	}
}

func TestUpstreamClientDoesNotFollowRedirects(t *testing.T) {
	internalTargetReached := false
	internalTarget := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		internalTargetReached = true
	}))
	defer internalTarget.Close()
	redirectingUpstream := httptest.NewServer(
		http.RedirectHandler(internalTarget.URL, http.StatusFound))
	defer redirectingUpstream.Close()

	client := newUpstreamClient(time.Second, newUpstreamTransport())
	response, err := client.Get(redirectingUpstream.URL)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusFound || internalTargetReached {
		t.Errorf("status = %d, target reached = %v; want the 302 returned, not followed",
			response.StatusCode, internalTargetReached)
	}
}

func TestServerRejectsOversizedHeaders(t *testing.T) {
	service := startService(t, map[string]string{}, testDependencies(nil))

	request, err := http.NewRequest(http.MethodGet, service.baseURL+"/livez", http.NoBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("X-Padding", strings.Repeat("a", 2*maxRequestHeaderBytes))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /livez: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("status = %d, want %d", response.StatusCode, http.StatusRequestHeaderFieldsTooLarge)
	}
	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v", err)
	}
}

func TestRunServesOperationalEndpointsOnAdminListener(t *testing.T) {
	fakeOpenMeteo := newFakeOpenMeteo(t)
	service := startService(t, map[string]string{
		config.EnvAdminHTTPAddress: "127.0.0.1:0",
		config.EnvGeocodingURL:     fakeOpenMeteo.URL + "/search",
		config.EnvForecastURL:      fakeOpenMeteo.URL + "/forecast",
	}, testDependencies(nil))
	record, _ := listeningRecord(service.output.String())
	if record.AdminAddress == "" {
		t.Fatalf("listening record = %+v, want an admin address", record)
	}
	adminBaseURL := "http://" + record.AdminAddress
	waitForStatus(t, adminBaseURL+"/ready", http.StatusOK)

	wantStatusCodes := map[string]int{
		service.baseURL + "/weather/London": http.StatusOK,
		service.baseURL + "/swagger/":       http.StatusOK,
		service.baseURL + "/metrics":        http.StatusNotFound,
		service.baseURL + "/health":         http.StatusNotFound,
		adminBaseURL + "/metrics":           http.StatusOK,
		adminBaseURL + "/livez":             http.StatusOK,
		adminBaseURL + "/health":            http.StatusOK,
		adminBaseURL + "/weather/London":    http.StatusNotFound,
	}
	for url, wantStatusCode := range wantStatusCodes {
		if statusCode, _ := get(t, url); statusCode != wantStatusCode {
			t.Errorf("GET %s = %d, want %d", url, statusCode, wantStatusCode)
		}
	}

	healthcheckEnvironment := fakeEnvironment(map[string]string{
		config.EnvHTTPAddress:      strings.TrimPrefix(service.baseURL, "http://"),
		config.EnvAdminHTTPAddress: record.AdminAddress,
	})
	if err := Healthcheck(context.Background(), healthcheckEnvironment,
		&http.Client{Timeout: time.Second}); err != nil {
		t.Errorf("Healthcheck() error = %v, want it to probe the admin listener", err)
	}
	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v", err)
	}
}

func TestRunReportsAdminListenFailure(t *testing.T) {
	occupiedListener := listenOnLoopback(t)
	defer func() { _ = occupiedListener.Close() }()

	err := run(context.Background(), fakeEnvironment(map[string]string{
		config.EnvHTTPAddress:      "127.0.0.1:0",
		config.EnvAdminHTTPAddress: occupiedListener.Addr().String(),
	}), &synchronizedBuffer{}, testDependencies(nil))
	if err == nil || !strings.Contains(err.Error(), occupiedListener.Addr().String()) {
		t.Errorf("run() error = %v, want a listen error for the admin address", err)
	}
}

func TestServeAllStopsEveryListenerWhenOneFails(t *testing.T) {
	failingListener := listenOnLoopback(t)
	_ = failingListener.Close()
	healthyListener := listenOnLoopback(t)

	result := make(chan error, 1)
	go func() {
		result <- serveAll(context.Background(), testConfig(time.Second), []boundListener{
			{listener: healthyListener, handler: http.NotFoundHandler()},
			{listener: failingListener, handler: http.NotFoundHandler()},
		}, &httpapi.Readiness{}, slog.New(slog.DiscardHandler))
	}()

	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "serve:") {
			t.Errorf("serveAll() error = %v, want the failed listener's error", err)
		}
	case <-time.After(testWaitTimeout):
		t.Fatal("serveAll kept running after a listener failed")
	}
}

// testMySQLDSN is a well-formed DSN; the tests replace the connection with sqlmock or point
// it at a closed port.
const testMySQLDSN = "weather:weather@tcp(127.0.0.1:1)/weather"

// sqlmockOpener returns a lookupLogOpener that hands out database, a sqlmock connection.
func sqlmockOpener(database *sql.DB) lookupLogOpener {
	return func(context.Context, lookuplog.OpenOptions) (*sql.DB, func() error, error) {
		return database, database.Close, nil
	}
}

func newSQLMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	return database, mock
}

func expectLookupInsert(mock sqlmock.Sqlmock) *sqlmock.ExpectedExec {
	return mock.ExpectExec("INSERT INTO weather_lookups").WithArgs(
		sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), "London",
		uint16(http.StatusOK), sqlmock.AnyArg(), sqlmock.AnyArg())
}

func TestRunLogsWeatherResponsesToMySQL(t *testing.T) {
	database, mock := newSQLMock(t)
	expectLookupInsert(mock).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectClose()

	migrated := false
	dependencies := testDependencies(nil)
	dependencies.openLookupLog = sqlmockOpener(database)
	dependencies.migrateLookupLog = func(context.Context, *sql.DB, fs.FS) error {
		migrated = true
		return nil
	}
	fakeOpenMeteo := newFakeOpenMeteo(t)
	service := startService(t, map[string]string{
		config.EnvMySQLDSN:     testMySQLDSN,
		config.EnvGeocodingURL: fakeOpenMeteo.URL + "/search",
		config.EnvForecastURL:  fakeOpenMeteo.URL + "/forecast",
	}, dependencies)

	if statusCode, _ := get(t, service.baseURL+"/weather/London"); statusCode != http.StatusOK {
		t.Fatalf("GET /weather/London = %d, want 200", statusCode)
	}
	// Probes and other routes are not logged.
	get(t, service.baseURL+"/livez")
	waitForStatus(t, service.baseURL+"/ready", http.StatusOK)
	deadline := time.Now().Add(testWaitTimeout)
	for {
		_, metrics := get(t, service.baseURL+"/metrics")
		if strings.Contains(metrics, `weather_lookup_log_entries_total{result="written"} 1`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lookup was never written; metrics:\n%s", metrics)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v", err)
	}
	if !migrated {
		t.Error("migrations were not applied at startup")
	}
	assertLogRecord(t, service.output.String(), "running with database; lookups are recorded",
		map[string]any{
			"level": "INFO", "database_address": "127.0.0.1:1", "database_name": "weather",
			"migrated": true,
		})
	if strings.Contains(service.output.String(), "weather:weather@") {
		t.Error("the log contains the DSN, which holds the password")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("database expectations: %v", err)
	}
}

func TestRunSkipsMigrationsWhenDisabled(t *testing.T) {
	database, mock := newSQLMock(t)
	mock.ExpectClose()
	dependencies := testDependencies(nil)
	dependencies.openLookupLog = sqlmockOpener(database)
	dependencies.migrateLookupLog = func(context.Context, *sql.DB, fs.FS) error {
		t.Error("migrations ran although MYSQL_MIGRATE=false")
		return nil
	}
	service := startService(t, map[string]string{
		config.EnvMySQLDSN:     testMySQLDSN,
		config.EnvMySQLMigrate: "false",
	}, dependencies)
	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v", err)
	}
}

func TestRunReportsLookupLogStartupFailures(t *testing.T) {
	database, mock := newSQLMock(t)
	mock.ExpectClose()
	migrationFailure := testDependencies(nil)
	migrationFailure.openLookupLog = sqlmockOpener(database)
	migrationFailure.migrateLookupLog = func(context.Context, *sql.DB, fs.FS) error {
		return errors.New("migration refused")
	}

	testCases := map[string]struct {
		dependencies     runDependencies
		wantErrorContain string
	}{
		"unreachable database": {testDependencies(nil), "lookup log: mysql ping"},
		"migration":            {migrationFailure, "lookup log: migration refused"},
	}
	for name, testCase := range testCases {
		t.Run(name, func(t *testing.T) {
			logOutput := &synchronizedBuffer{}
			err := run(context.Background(), fakeEnvironment(map[string]string{
				config.EnvHTTPAddress: "127.0.0.1:0",
				config.EnvMySQLDSN:    testMySQLDSN,
			}), logOutput, testCase.dependencies)
			if err == nil || !strings.Contains(err.Error(), testCase.wantErrorContain) {
				t.Errorf("run() error = %v, want it to contain %q", err, testCase.wantErrorContain)
			}
			assertLogRecord(t, logOutput.String(), "database unavailable; not starting",
				map[string]any{"level": "ERROR", "database_address": "127.0.0.1:1"})
		})
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("the database was not closed after the failed migration: %v", err)
	}
}

func TestLookupLogShutdownReportsLostEntriesAndCloseFailures(t *testing.T) {
	database, mock := newSQLMock(t)
	expectLookupInsert(mock).WillDelayFor(time.Second).WillReturnResult(sqlmock.NewResult(1, 1))
	// sql.DB.Close does not report a connection still in use, so the closer fails directly.
	openWithFailingClose := func(
		context.Context, lookuplog.OpenOptions,
	) (*sql.DB, func() error, error) {
		return database, func() error { return errors.New("close refused") }, nil
	}

	registry := prometheus.NewRegistry()
	telemetry, err := observability.NewTelemetry(observability.TelemetryOptions{Registry: registry})
	if err != nil {
		t.Fatalf("NewTelemetry() error = %v", err)
	}
	logOutput := &synchronizedBuffer{}
	logger := observability.NewLogger(logOutput, slog.LevelInfo)
	instruments, err := observability.NewInstruments(telemetry.Meter(), telemetry.Tracer(),
		logger, health.NewChecker(nil, health.Options{}))
	if err != nil {
		t.Fatalf("NewInstruments() error = %v", err)
	}
	mysqlConfig, _ := mysqlDriver.ParseDSN(testMySQLDSN)

	middleware, stop, err := startLookupLog(context.Background(), handlerParts{
		serviceConfig: config.Config{
			MySQL: mysqlConfig, LookupLogQueueSize: 1, LookupLogWriteTimeout: 2 * time.Second,
			ShutdownTimeout: 20 * time.Millisecond,
		},
		telemetry:     telemetry,
		logger:        logger,
		openLookupLog: openWithFailingClose,
	}, instruments)
	if err != nil {
		t.Fatalf("startLookupLog() error = %v", err)
	}

	router := http.NewServeMux()
	router.HandleFunc(httpapi.RouteWeather, func(responseWriter http.ResponseWriter, _ *http.Request) {
		_, _ = responseWriter.Write([]byte("{}"))
	})
	middleware(router).ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/weather/London", nil))
	// Give the queue time to pick the entry up, so it is mid-write at shutdown.
	time.Sleep(50 * time.Millisecond)
	stop()

	for _, want := range []string{"lookup log entries lost at shutdown", "close refused"} {
		if !strings.Contains(logOutput.String(), want) {
			t.Errorf("log = %q, want %q", logOutput.String(), want)
		}
	}
}

func TestRunWarnsWhenRunningWithoutDatabase(t *testing.T) {
	service := startService(t, map[string]string{}, testDependencies(nil))
	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v", err)
	}
	assertLogRecord(t, service.output.String(),
		"running without database; lookups are not recorded",
		map[string]any{"level": "WARN", "reason": "MYSQL_DSN is unset"})
}

// assertLogRecord fails unless logOutput has a JSON record with message whose fields include
// every one in want.
func assertLogRecord(t *testing.T, logOutput, message string, want map[string]any) {
	t.Helper()
	for line := range strings.SplitSeq(logOutput, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != message {
			continue
		}
		for key, wantValue := range want {
			if record[key] != wantValue {
				t.Errorf("log record %q has %s = %v, want %v", message, key, record[key], wantValue)
			}
		}
		return
	}
	t.Errorf("no log record %q in:\n%s", message, logOutput)
}

func TestRunCountsARetriedCallOnceAndEachRequestItSent(t *testing.T) {
	var forecastRequests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(
		func(responseWriter http.ResponseWriter, request *http.Request) {
			switch {
			case request.URL.Path == "/search":
				_, _ = responseWriter.Write([]byte(`{"results":[{"name":"London",` +
					`"country":"United Kingdom","latitude":51.5,"longitude":-0.12}]}`))
			// The lookup's first forecast request fails; its retry succeeds.
			case request.URL.Query().Get("latitude") == "51.5" && forecastRequests.Add(1) == 1:
				responseWriter.WriteHeader(http.StatusServiceUnavailable)
			default:
				_, _ = responseWriter.Write([]byte(`{"current":{"time":1798583400,` +
					`"temperature_2m":11.0,"weather_code":3}}`))
			}
		}))
	t.Cleanup(upstream.Close)
	service := startService(t, map[string]string{
		config.EnvGeocodingURL:           upstream.URL + "/search",
		config.EnvForecastURL:            upstream.URL + "/forecast",
		config.EnvUpstreamRetryBaseDelay: "1ms",
	}, testDependencies(nil))

	if statusCode, _ := get(t, service.baseURL+"/weather/London"); statusCode != http.StatusOK {
		t.Fatalf("GET /weather/London = %d, want 200 after the retry", statusCode)
	}
	_, metrics := get(t, service.baseURL+"/metrics")
	for _, want := range []string{
		`upstream_calls_total{endpoint="forecast",outcome="success",purpose="lookup"} 1`,
		`upstream_requests_total{purpose="lookup",result="server_error",server_address="127.0.0.1"} 1`,
		`upstream_retries_total{reason="status_503",server_address="127.0.0.1"} 1`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("/metrics does not contain %q", want)
		}
	}
	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v", err)
	}
}
