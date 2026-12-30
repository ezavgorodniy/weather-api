// Package observability sets up OpenTelemetry metrics and tracing for the service and exposes
// the metrics in Prometheus format.
//
// Instrumentation uses the OpenTelemetry API so it follows the HTTP semantic conventions and
// stays vendor-neutral. Metrics are pulled by Prometheus from /metrics; traces are pushed over
// OTLP when an exporter is configured.
package observability

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	otelprometheus "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// instrumentationScope names the meter and tracer this package hands out for domain telemetry.
const instrumentationScope = "github.com/ezavgorodniy/weather-api"

// Resource limits on telemetry, which records request data a client controls.
const (
	// maxSpanAttributeBytes truncates span attribute values, such as the request path and
	// user agent, so an oversized request cannot hold megabytes in the export queue.
	maxSpanAttributeBytes = 256
	// maxConcurrentScrapes and scrapeTimeout bound the cost of /metrics requests.
	maxConcurrentScrapes = 4
	scrapeTimeout        = 10 * time.Second
)

// MetricsRegistry is where Prometheus collectors are registered and gathered from.
// *prometheus.Registry satisfies it.
type MetricsRegistry interface {
	prometheus.Registerer
	prometheus.Gatherer
}

// TelemetryOptions configures NewTelemetry.
type TelemetryOptions struct {
	// ServiceName becomes the service.name resource attribute on every metric and span.
	ServiceName string
	// Registry receives the OpenTelemetry metrics plus Go runtime and process collectors.
	// Use a dedicated registry, not prometheus.DefaultRegisterer, so nothing else can add
	// metrics to the service's /metrics output.
	Registry MetricsRegistry
	// SpanExporter receives finished spans. When nil, spans are still created, so trace IDs
	// exist for log correlation, but they are not sent anywhere.
	SpanExporter sdktrace.SpanExporter
}

// Telemetry owns the metric and trace pipelines.
type Telemetry struct {
	meterProvider  *sdkmetric.MeterProvider
	tracerProvider *sdktrace.TracerProvider
	propagator     propagation.TextMapPropagator
	metricsHandler http.Handler
}

// NewTelemetry builds the metric and trace pipelines described by options.
func NewTelemetry(options TelemetryOptions) (*Telemetry, error) {
	serviceResource := resource.NewSchemaless(attribute.String("service.name", options.ServiceName))

	prometheusExporter, err := otelprometheus.New(
		otelprometheus.WithRegisterer(options.Registry),
		otelprometheus.WithoutScopeInfo(),
	)
	if err != nil {
		return nil, fmt.Errorf("prometheus exporter: %w", err)
	}

	runtimeCollectors := []prometheus.Collector{
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	}
	for _, collector := range runtimeCollectors {
		if err := options.Registry.Register(collector); err != nil {
			return nil, fmt.Errorf("register runtime collector: %w", err)
		}
	}

	spanLimits := sdktrace.NewSpanLimits()
	spanLimits.AttributeValueLengthLimit = maxSpanAttributeBytes
	tracerProviderOptions := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(serviceResource),
		sdktrace.WithRawSpanLimits(spanLimits),
	}
	if options.SpanExporter != nil {
		tracerProviderOptions = append(tracerProviderOptions,
			sdktrace.WithBatcher(options.SpanExporter))
	}

	return &Telemetry{
		meterProvider: sdkmetric.NewMeterProvider(
			sdkmetric.WithReader(prometheusExporter),
			sdkmetric.WithResource(serviceResource),
		),
		tracerProvider: sdktrace.NewTracerProvider(tracerProviderOptions...),
		// Only W3C trace context is accepted from callers. Baggage is not: nothing here uses
		// it, and accepting it would let any client attach data to every downstream call.
		propagator: propagation.TraceContext{},
		metricsHandler: promhttp.HandlerFor(options.Registry, promhttp.HandlerOpts{
			// Counts scrape failures in promhttp_metric_handler_errors_total.
			Registry:            options.Registry,
			MaxRequestsInFlight: maxConcurrentScrapes,
			Timeout:             scrapeTimeout,
		}),
	}, nil
}

// MetricsHandler serves the registry in the Prometheus exposition format.
func (telemetry *Telemetry) MetricsHandler() http.Handler {
	return telemetry.metricsHandler
}

// MeterProvider returns the provider behind every metric, for libraries that instrument
// themselves, such as the database driver.
func (telemetry *Telemetry) MeterProvider() metric.MeterProvider {
	return telemetry.meterProvider
}

// TracerProvider returns the provider behind every span, for libraries that instrument
// themselves.
func (telemetry *Telemetry) TracerProvider() trace.TracerProvider {
	return telemetry.tracerProvider
}

// Meter returns the meter for domain metrics.
func (telemetry *Telemetry) Meter() metric.Meter {
	return telemetry.meterProvider.Meter(instrumentationScope)
}

// Tracer returns the tracer for domain spans.
func (telemetry *Telemetry) Tracer() trace.Tracer {
	return telemetry.tracerProvider.Tracer(instrumentationScope)
}

// InstrumentServer wraps router, which must be an http.ServeMux or behave like one, so every
// request produces a server span and http.server.* metrics labelled with the matched route
// pattern. Using the pattern, not the raw path, keeps label cardinality bounded: a request to
// an unknown path has no route label at all.
//
// middlewares run inside the span, outermost first, so they can log the trace ID. Route
// tracking stays directly around router, which otelhttp requires because middleware that
// copies the request would otherwise hide the matched pattern from it.
//
// Probe and scrape endpoints are not instrumented, so they do not drown out real traffic.
func (telemetry *Telemetry) InstrumentServer(
	operation string, router http.Handler, middlewares ...func(http.Handler) http.Handler,
) http.Handler {
	handler := otelhttp.RouteMiddleware(router)
	for index := len(middlewares) - 1; index >= 0; index-- {
		handler = middlewares[index](handler)
	}
	return otelhttp.NewHandler(
		handler,
		operation,
		otelhttp.WithRouteTracking(),
		otelhttp.WithMeterProvider(telemetry.meterProvider),
		otelhttp.WithTracerProvider(telemetry.tracerProvider),
		otelhttp.WithPropagators(telemetry.propagator),
		otelhttp.WithFilter(isApplicationRequest),
	)
}

// InstrumentTransport wraps base so every upstream call produces a client span and records
// http.client.* metrics by upstream host. No trace context is sent: the upstream is a third
// party that does not take part in the trace, so the headers would only expose internal IDs.
func (telemetry *Telemetry) InstrumentTransport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(
		base,
		otelhttp.WithMeterProvider(telemetry.meterProvider),
		otelhttp.WithTracerProvider(telemetry.tracerProvider),
		otelhttp.WithPropagators(propagation.NewCompositeTextMapPropagator()),
	)
}

// Shutdown flushes pending spans and stops both pipelines.
func (telemetry *Telemetry) Shutdown(ctx context.Context) error {
	return errors.Join(
		telemetry.tracerProvider.Shutdown(ctx),
		telemetry.meterProvider.Shutdown(ctx),
	)
}

// Paths excluded from server instrumentation.
const (
	pathLiveness = "/livez"
	pathHealth   = "/health"
	pathReady    = "/ready"
	pathMetrics  = "/metrics"
)

// isApplicationRequest reports whether request is real traffic rather than a probe or scrape.
func isApplicationRequest(request *http.Request) bool {
	switch request.URL.Path {
	case pathLiveness, pathHealth, pathReady, pathMetrics:
		return false
	default:
		return true
	}
}
