package observability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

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

func TestInstrumentTransportRecordsClientMetricsAndPropagates(t *testing.T) {
	telemetry := newTestTelemetry(t, tracetest.NewInMemoryExporter())

	var receivedTraceParent string
	upstream := httptest.NewServer(http.HandlerFunc(
		func(_ http.ResponseWriter, request *http.Request) {
			receivedTraceParent = request.Header.Get("Traceparent")
		}))
	defer upstream.Close()

	client := &http.Client{Transport: telemetry.InstrumentTransport(http.DefaultTransport)}
	response, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatalf("GET upstream: %v", err)
	}
	_ = response.Body.Close()

	if receivedTraceParent == "" {
		t.Error("upstream did not receive a traceparent header")
	}
	assertContains(t, scrape(t, telemetry), "http_client_request_duration_seconds_count{")
}

func TestInstrumentedLookerRecordsOutcomes(t *testing.T) {
	spanExporter := tracetest.NewInMemoryExporter()
	telemetry := newTestTelemetry(t, spanExporter)

	failingLookup := &fakeLooker{err: fmt.Errorf("forecast: %w", weather.ErrUpstreamTimeout)}
	looker, err := NewInstrumentedWeatherLooker(failingLookup, telemetry.Meter(), telemetry.Tracer())
	if err != nil {
		t.Fatalf("NewInstrumentedWeatherLooker() error = %v", err)
	}
	if _, err := looker.Lookup(context.Background(), "Slowtown"); err == nil {
		t.Fatal("Lookup() error = nil, want the wrapped error")
	}

	succeedingLooker, err := NewInstrumentedWeatherLooker(
		&fakeLooker{}, telemetry.Meter(), telemetry.Tracer())
	if err != nil {
		t.Fatalf("NewInstrumentedWeatherLooker() error = %v", err)
	}
	if _, err := succeedingLooker.Lookup(context.Background(), "London"); err != nil {
		t.Fatalf("Lookup() error = %v, want nil", err)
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

func TestNewInstrumentedLookerReportsInstrumentFailure(t *testing.T) {
	_, err := NewInstrumentedWeatherLooker(&fakeLooker{}, failingMeter{}, nil)
	if err == nil || !strings.Contains(err.Error(), "counter refused") {
		t.Errorf("NewInstrumentedWeatherLooker() error = %v, want the instrument error", err)
	}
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
