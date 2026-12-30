package observability

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// failingRegistry is a MetricsRegistry whose Register fails after allowedRegistrations
// successful calls, to exercise NewTelemetry's error paths.
type failingRegistry struct {
	*prometheus.Registry

	allowedRegistrations int
}

func (registry *failingRegistry) Register(collector prometheus.Collector) error {
	if registry.allowedRegistrations == 0 {
		return errors.New("registration refused")
	}
	registry.allowedRegistrations--
	return registry.Registry.Register(collector)
}

// fakeLooker returns a canned error.
type fakeLooker struct {
	err error
}

func (looker *fakeLooker) Lookup(context.Context, string) (weather.Report, error) {
	return weather.Report{}, looker.err
}

// failingMeter fails to create counters, to exercise the instrument error path.
type failingMeter struct {
	noop.Meter
}

func (failingMeter) Int64Counter(
	string, ...metric.Int64CounterOption,
) (metric.Int64Counter, error) {
	return noop.Int64Counter{}, errors.New("counter refused")
}

func newTestTelemetry(t *testing.T, spanExporter *tracetest.InMemoryExporter) *Telemetry {
	t.Helper()
	options := TelemetryOptions{ServiceName: "test-service", Registry: prometheus.NewRegistry()}
	if spanExporter != nil {
		options.SpanExporter = spanExporter
	}
	telemetry, err := NewTelemetry(options)
	if err != nil {
		t.Fatalf("NewTelemetry() error = %v", err)
	}
	return telemetry
}

// flushSpans pushes batched spans to the exporter. Shutdown would also flush, but the
// in-memory exporter discards what it holds when it is shut down.
func flushSpans(t *testing.T, telemetry *Telemetry) {
	t.Helper()
	if err := telemetry.tracerProvider.ForceFlush(context.Background()); err != nil {
		t.Fatalf("ForceFlush() error = %v", err)
	}
}

func scrape(t *testing.T, telemetry *Telemetry) string {
	t.Helper()
	responseRecorder := httptest.NewRecorder()
	telemetry.MetricsHandler().ServeHTTP(responseRecorder,
		httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, err := io.ReadAll(responseRecorder.Body)
	if err != nil {
		t.Fatalf("read metrics: %v", err)
	}
	return string(body)
}

func assertContains(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		if !strings.Contains(haystack, needle) {
			t.Errorf("output does not contain %q", needle)
		}
	}
}

func TestMetricsIncludeRuntimeCollectors(t *testing.T) {
	telemetry := newTestTelemetry(t, nil)
	assertContains(t, scrape(t, telemetry), "go_goroutines", "process_cpu_seconds_total")
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown() error = %v", err)
	}
}

func TestNewTelemetryReportsRegistrationFailures(t *testing.T) {
	testCases := map[string]int{
		"prometheus exporter": 0,
		"runtime collector":   1,
	}
	for name, allowedRegistrations := range testCases {
		t.Run(name, func(t *testing.T) {
			_, err := NewTelemetry(TelemetryOptions{Registry: &failingRegistry{
				Registry:             prometheus.NewRegistry(),
				allowedRegistrations: allowedRegistrations,
			}})
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("NewTelemetry() error = %v, want an error mentioning %q", err, name)
			}
		})
	}
}

func TestInstrumentServerRecordsRouteMetricsAndSpans(t *testing.T) {
	spanExporter := tracetest.NewInMemoryExporter()
	telemetry := newTestTelemetry(t, spanExporter)

	router := http.NewServeMux()
	router.HandleFunc("GET /items/{id}", func(responseWriter http.ResponseWriter, _ *http.Request) {
		responseWriter.WriteHeader(http.StatusTeapot)
	})
	router.HandleFunc("GET /health", func(http.ResponseWriter, *http.Request) {})
	handler := telemetry.InstrumentServer("test-operation", router)

	for _, target := range []string{"/items/1", "/items/2", "/health", "/unknown"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
	}

	metrics := scrape(t, telemetry)
	assertContains(t, metrics,
		`http_server_request_duration_seconds_count{`,
		`http_route="/items/{id}"`,
		`http_response_status_code="418"`,
		`service_name="test-service"`)
	if strings.Contains(metrics, `/items/1`) || strings.Contains(metrics, `/health`) {
		t.Error("metrics carry a raw path or a probe route; want only route patterns")
	}

	flushSpans(t, telemetry)
	spanNames := make([]string, 0, len(spanExporter.GetSpans()))
	for _, span := range spanExporter.GetSpans() {
		spanNames = append(spanNames, span.Name)
	}
	// Two /items requests and the unmatched one; /health is filtered out.
	if len(spanNames) != 3 || spanNames[0] != "GET /items/{id}" {
		t.Errorf("span names = %v, want 3 spans starting with %q", spanNames, "GET /items/{id}")
	}
}

func TestInstrumentTransportRecordsClientMetricsWithoutPropagating(t *testing.T) {
	telemetry := newTestTelemetry(t, tracetest.NewInMemoryExporter())

	var receivedHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(
		func(_ http.ResponseWriter, request *http.Request) {
			receivedHeaders = request.Header.Clone()
		}))
	defer upstream.Close()

	// The outgoing call is made inside a sampled span, so a propagating transport would
	// send its context.
	ctx, span := telemetry.Tracer().Start(context.Background(), "caller")
	defer span.End()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL, http.NoBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Baggage", "tenant=internal")
	client := &http.Client{Transport: telemetry.InstrumentTransport(http.DefaultTransport)}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET upstream: %v", err)
	}
	_ = response.Body.Close()

	if traceParent := receivedHeaders.Get("Traceparent"); traceParent != "" {
		t.Errorf("upstream received traceparent %q, want no trace context sent", traceParent)
	}
	assertContains(t, scrape(t, telemetry), "http_client_request_duration_seconds_count{")
}

func TestServerAcceptsTraceContextButNotBaggage(t *testing.T) {
	telemetry := newTestTelemetry(t, tracetest.NewInMemoryExporter())

	var spanContext trace.SpanContext
	var baggageMembers int
	router := http.NewServeMux()
	router.HandleFunc("GET /items", func(_ http.ResponseWriter, request *http.Request) {
		spanContext = trace.SpanContextFromContext(request.Context())
		baggageMembers = baggage.FromContext(request.Context()).Len()
	})
	request := httptest.NewRequest(http.MethodGet, "/items", nil)
	request.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	request.Header.Set("Baggage", "tenant=internal")
	telemetry.InstrumentServer("test-operation", router).ServeHTTP(httptest.NewRecorder(), request)

	if spanContext.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("trace ID = %s, want the caller's", spanContext.TraceID())
	}
	if baggageMembers != 0 {
		t.Errorf("baggage has %d members, want the caller's baggage ignored", baggageMembers)
	}
}

func TestSpanAttributesAreTruncated(t *testing.T) {
	spanExporter := tracetest.NewInMemoryExporter()
	telemetry := newTestTelemetry(t, spanExporter)
	router := http.NewServeMux()
	router.HandleFunc("GET /items", func(http.ResponseWriter, *http.Request) {})

	request := httptest.NewRequest(http.MethodGet, "/items", nil)
	request.Header.Set("User-Agent", strings.Repeat("a", 10*maxSpanAttributeBytes))
	telemetry.InstrumentServer("test-operation", router).ServeHTTP(httptest.NewRecorder(), request)
	flushSpans(t, telemetry)

	spans := spanExporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	for _, attribute := range spans[0].Attributes {
		if value := attribute.Value.String(); len(value) > maxSpanAttributeBytes {
			t.Errorf("attribute %s is %d bytes, want at most %d",
				attribute.Key, len(value), maxSpanAttributeBytes)
		}
	}
}

func TestInstrumentedLookerRecordsOutcomes(t *testing.T) {
	spanExporter := tracetest.NewInMemoryExporter()
	telemetry := newTestTelemetry(t, spanExporter)
	logOutput := &bytes.Buffer{}

	instruments := newTestInstruments(t, telemetry, logOutput)

	failingLookup := &fakeLooker{err: fmt.Errorf("forecast: %w", weather.ErrUpstreamTimeout)}
	looker := instruments.InstrumentLooker(failingLookup)
	if _, err := looker.Lookup(context.Background(), "Slowtown"); err == nil {
		t.Fatal("Lookup() error = nil, want the wrapped error")
	}

	succeedingLooker := instruments.InstrumentLooker(&fakeLooker{})
	if _, err := succeedingLooker.Lookup(context.Background(), "London"); err != nil {
		t.Fatalf("Lookup() error = %v, want nil", err)
	}

	// Only the upstream failure is logged; the access log covers the rest.
	assertContains(t, logOutput.String(), "weather lookup failed", "Slowtown", "upstream timeout")
	if strings.Count(logOutput.String(), "\n") != 1 {
		t.Errorf("log = %q, want exactly one line", logOutput.String())
	}
	assertContains(t, scrape(t, telemetry),
		`weather_lookups_total{outcome="upstream_timeout"`,
		`weather_lookups_total{outcome="success"`,
		`weather_lookup_duration_seconds_bucket{outcome="success"`)

	flushSpans(t, telemetry)
	spans := spanExporter.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(spans))
	}
	if spans[0].Name != "weather.Lookup" || spans[0].Status.Code != codes.Error {
		t.Errorf("failed lookup span = %q with status %v, want weather.Lookup with Error",
			spans[0].Name, spans[0].Status.Code)
	}
	if spans[1].Status.Code == codes.Error {
		t.Error("successful lookup span has error status")
	}
}

func TestNewInstrumentsReportsInstrumentFailure(t *testing.T) {
	_, err := NewInstruments(failingMeter{}, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "counter refused") {
		t.Errorf("NewInstruments() error = %v, want the instrument error", err)
	}
}

func TestRecordRetryCountsAndLogs(t *testing.T) {
	telemetry := newTestTelemetry(t, nil)
	logOutput := &bytes.Buffer{}
	instruments := newTestInstruments(t, telemetry, logOutput)

	request := httptest.NewRequest(http.MethodGet, "https://api.open-meteo.com/v1/forecast", nil)
	instruments.RecordRetry(context.Background(), request, 2, "status_503")

	assertContains(t, scrape(t, telemetry),
		`upstream_retries_total{reason="status_503",server_address="api.open-meteo.com"} 1`)
	assertContains(t, logOutput.String(),
		"retrying upstream request", `"next_attempt":2`, `"reason":"status_503"`)
}

func newTestInstruments(t *testing.T, telemetry *Telemetry, logOutput *bytes.Buffer) *Instruments {
	t.Helper()
	instruments, err := NewInstruments(telemetry.Meter(), telemetry.Tracer(),
		NewLogger(logOutput, slog.LevelInfo), &fakeHealthReporter{})
	if err != nil {
		t.Fatalf("NewInstruments() error = %v", err)
	}
	return instruments
}

func TestClassifyLookupError(t *testing.T) {
	testCases := map[string]error{
		OutcomeSuccess:             nil,
		OutcomeInvalidLocation:     weather.ErrInvalidLocation,
		OutcomeLocationNotFound:    fmt.Errorf("geocode: %w", weather.ErrLocationNotFound),
		OutcomeUpstreamTimeout:     weather.ErrUpstreamTimeout,
		OutcomeUpstreamUnavailable: weather.ErrUpstreamUnavailable,
		OutcomeError:               errors.New("other"),
	}
	for wantOutcome, err := range testCases {
		if outcome := ClassifyLookupError(err); outcome != wantOutcome {
			t.Errorf("ClassifyLookupError(%v) = %q, want %q", err, outcome, wantOutcome)
		}
	}
}

func TestIsServerSideOutcome(t *testing.T) {
	serverSide := map[string]bool{
		OutcomeSuccess: false, OutcomeInvalidLocation: false, OutcomeLocationNotFound: false,
		OutcomeUpstreamTimeout: true, OutcomeUpstreamUnavailable: true, OutcomeError: true,
	}
	for outcome, want := range serverSide {
		if got := isServerSideOutcome(outcome); got != want {
			t.Errorf("isServerSideOutcome(%q) = %v, want %v", outcome, got, want)
		}
	}
}

func TestInstrumentServerRunsMiddlewaresInsideSpanInOrder(t *testing.T) {
	telemetry := newTestTelemetry(t, tracetest.NewInMemoryExporter())

	var calls []string
	recordingMiddleware := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
				spanContext := trace.SpanContextFromContext(request.Context())
				calls = append(calls, fmt.Sprintf("%s:span=%v", name, spanContext.IsValid()))
				next.ServeHTTP(responseWriter, request)
			})
		}
	}
	router := http.NewServeMux()
	router.HandleFunc("GET /items", func(http.ResponseWriter, *http.Request) {
		calls = append(calls, "handler")
	})

	handler := telemetry.InstrumentServer("test-operation", router,
		recordingMiddleware("outer"), recordingMiddleware("inner"))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/items", nil))

	want := []string{"outer:span=true", "inner:span=true", "handler"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %v, want %v", calls, want)
	}
}

// fakeHealthReporter returns a canned report.
type fakeHealthReporter struct {
	report health.Report
}

func (reporter *fakeHealthReporter) Report() health.Report {
	return reporter.report
}

func TestDependencyUpGauge(t *testing.T) {
	telemetry := newTestTelemetry(t, nil)
	reporter := &fakeHealthReporter{report: health.Report{
		Dependencies: map[string]health.DependencyResult{
			"geocoding": {Status: health.StatusUp},
			"forecast":  {Status: health.StatusDown},
			"other":     {Status: health.StatusUnknown},
		},
	}}
	if _, err := NewInstruments(telemetry.Meter(), telemetry.Tracer(),
		slog.New(slog.DiscardHandler), reporter); err != nil {
		t.Fatalf("NewInstruments() error = %v", err)
	}

	assertContains(t, scrape(t, telemetry),
		`dependency_up{dependency="geocoding"} 1`,
		`dependency_up{dependency="forecast"} 0`,
		`dependency_up{dependency="other"} 0`)
}

func TestLogHealthTransition(t *testing.T) {
	logOutput := &bytes.Buffer{}
	logTransition := LogHealthTransition(NewLogger(logOutput, slog.LevelInfo))

	logTransition(context.Background(), "forecast", health.StatusUp, health.StatusDown,
		errors.New("status 503"))
	logTransition(context.Background(), "forecast", health.StatusDown, health.StatusUp, nil)

	records := logRecords(t, logOutput)
	if len(records) != 2 || records[0]["level"] != "WARN" || records[0]["error"] != "status 503" ||
		records[1]["level"] != "INFO" || records[1]["to"] != "up" {
		t.Errorf("records = %v, want a WARN with the error, then an INFO recovery", records)
	}
}

func TestRecordCacheLookupCountsHitsAndMisses(t *testing.T) {
	telemetry := newTestTelemetry(t, nil)
	instruments := newTestInstruments(t, telemetry, &bytes.Buffer{})

	instruments.RecordCacheLookup(context.Background(), "geocoding", true)
	instruments.RecordCacheLookup(context.Background(), "geocoding", true)
	instruments.RecordCacheLookup(context.Background(), "forecast", false)

	assertContains(t, scrape(t, telemetry),
		`weather_cache_lookups_total{cache="geocoding",result="hit"} 2`,
		`weather_cache_lookups_total{cache="forecast",result="miss"} 1`)
}

func TestRecordLookupLogCountsResults(t *testing.T) {
	telemetry := newTestTelemetry(t, nil)
	instruments := newTestInstruments(t, telemetry, &bytes.Buffer{})
	instruments.RecordLookupLog(context.Background(), "written")
	instruments.RecordLookupLog(context.Background(), "dropped")

	assertContains(t, scrape(t, telemetry),
		`weather_lookup_log_entries_total{result="written"} 1`,
		`weather_lookup_log_entries_total{result="dropped"} 1`)
}

func TestTelemetryExposesItsProviders(t *testing.T) {
	telemetry := newTestTelemetry(t, nil)
	if telemetry.MeterProvider() == nil || telemetry.TracerProvider() == nil {
		t.Error("providers are nil")
	}
}
