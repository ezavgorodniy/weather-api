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

	tracerProviderOptions := []sdktrace.TracerProviderOption{sdktrace.WithResource(serviceResource)}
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
		propagator: propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{}, propagation.Baggage{}),
		metricsHandler: promhttp.HandlerFor(options.Registry, promhttp.HandlerOpts{
			// Counts scrape failures in promhttp_metric_handler_errors_total.
			Registry: options.Registry,
		}),
	}, nil
}

// MetricsHandler serves the registry in the Prometheus exposition format.
func (telemetry *Telemetry) MetricsHandler() http.Handler {
	return telemetry.metricsHandler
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

// InstrumentTransport wraps base so every upstream call produces a client span, propagates
// the trace context, and records http.client.* metrics by upstream host.
func (telemetry *Telemetry) InstrumentTransport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(
		base,
		otelhttp.WithMeterProvider(telemetry.meterProvider),
		otelhttp.WithTracerProvider(telemetry.tracerProvider),
		otelhttp.WithPropagators(telemetry.propagator),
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
