package observability

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// Lookup outcomes, used as the value of the outcome attribute. They are a fixed set so the
// metric's cardinality is bounded.
const (
	OutcomeSuccess             = "success"
	OutcomeInvalidLocation     = "invalid_location"
	OutcomeLocationNotFound    = "location_not_found"
	OutcomeUpstreamTimeout     = "upstream_timeout"
	OutcomeUpstreamUnavailable = "upstream_unavailable"
	OutcomeError               = "error"
)

// outcomeAttributeKey is the attribute that carries a lookup outcome.
const outcomeAttributeKey = attribute.Key("outcome")

// WeatherLooker is the operation InstrumentedWeatherLooker decorates.
type WeatherLooker interface {
	Lookup(ctx context.Context, location string) (weather.Report, error)
}

// InstrumentedWeatherLooker decorates a WeatherLooker with a span, outcome metrics, and
// failure logs, so the domain code stays free of telemetry concerns.
type InstrumentedWeatherLooker struct {
	next           WeatherLooker
	tracer         trace.Tracer
	logger         *slog.Logger
	lookupCounter  metric.Int64Counter
	lookupDuration metric.Float64Histogram
}

var _ WeatherLooker = (*InstrumentedWeatherLooker)(nil)

// NewInstrumentedWeatherLooker wraps next. It records:
//
//	weather.lookups          counter, by outcome
//	weather.lookup.duration  histogram in seconds, by outcome
//
// and logs server-side failures with their full error, which API responses leave out.
func NewInstrumentedWeatherLooker(
	next WeatherLooker, meter metric.Meter, tracer trace.Tracer, logger *slog.Logger,
) (*InstrumentedWeatherLooker, error) {
	lookupCounter, counterErr := meter.Int64Counter("weather.lookups",
		metric.WithDescription("Weather lookups by outcome."),
		metric.WithUnit("{lookup}"))
	lookupDuration, histogramErr := meter.Float64Histogram("weather.lookup.duration",
		metric.WithDescription("Time to answer a weather lookup, including upstream calls."),
		metric.WithUnit("s"),
		// Seconds. A lookup is two upstream calls, so the buckets run from fast answers up to
		// the default 5s upstream timeout and beyond.
		metric.WithExplicitBucketBoundaries(0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10))
	if err := errors.Join(counterErr, histogramErr); err != nil {
		return nil, fmt.Errorf("create lookup instruments: %w", err)
	}

	return &InstrumentedWeatherLooker{
		next:           next,
		tracer:         tracer,
		logger:         logger,
		lookupCounter:  lookupCounter,
		lookupDuration: lookupDuration,
	}, nil
}

// Lookup calls the wrapped looker inside a span and records its outcome and duration.
func (looker *InstrumentedWeatherLooker) Lookup(
	ctx context.Context, location string,
) (weather.Report, error) {
	ctx, span := looker.tracer.Start(ctx, "weather.Lookup",
		trace.WithAttributes(attribute.String("weather.location.query", location)))
	defer span.End()

	startedAt := time.Now()
	report, err := looker.next.Lookup(ctx, location)
	elapsedSeconds := time.Since(startedAt).Seconds()

	outcome := ClassifyLookupError(err)
	outcomeAttributes := metric.WithAttributes(outcomeAttributeKey.String(outcome))
	looker.lookupCounter.Add(ctx, 1, outcomeAttributes)
	looker.lookupDuration.Record(ctx, elapsedSeconds, outcomeAttributes)

	span.SetAttributes(outcomeAttributeKey.String(outcome))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, outcome)
	}
	if isServerSideOutcome(outcome) {
		looker.logger.WarnContext(ctx, "weather lookup failed",
			slog.String("location", location),
			slog.String(string(outcomeAttributeKey), outcome),
			slog.String("error", err.Error()))
	}
	return report, err
}

// isServerSideOutcome reports whether outcome is a failure on our side or the provider's, as
// opposed to a bad or unknown location, which the access log already shows.
func isServerSideOutcome(outcome string) bool {
	switch outcome {
	case OutcomeUpstreamTimeout, OutcomeUpstreamUnavailable, OutcomeError:
		return true
	default:
		return false
	}
}

// ClassifyLookupError maps a lookup error to one of the Outcome constants. A nil error is
// OutcomeSuccess.
func ClassifyLookupError(err error) string {
	switch {
	case err == nil:
		return OutcomeSuccess
	case errors.Is(err, weather.ErrInvalidLocation):
		return OutcomeInvalidLocation
	case errors.Is(err, weather.ErrLocationNotFound):
		return OutcomeLocationNotFound
	case errors.Is(err, weather.ErrUpstreamTimeout):
		return OutcomeUpstreamTimeout
	case errors.Is(err, weather.ErrUpstreamUnavailable):
		return OutcomeUpstreamUnavailable
	default:
		return OutcomeError
	}
}
