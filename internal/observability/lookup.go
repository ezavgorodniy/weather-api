package observability

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/ezavgorodniy/weather-api/internal/health"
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

// Instruments holds the domain-level metrics, and the tracer and logger they report with.
type Instruments struct {
	tracer         trace.Tracer
	logger         *slog.Logger
	lookupCounter  metric.Int64Counter
	lookupDuration metric.Float64Histogram
	retryCounter   metric.Int64Counter
	cacheLookups   metric.Int64Counter
	lookupLog      metric.Int64Counter
}

// HealthReporter reports the latest dependency health. health.Checker satisfies it.
type HealthReporter interface {
	Report() health.Report
}

// NewInstruments creates the domain metrics:
//
//	weather.lookups          counter, by outcome
//	weather.lookup.duration  histogram in seconds, by outcome
//	upstream.retries         counter, by server.address and reason
//	dependency.up            gauge, 1 when a dependency is up, by dependency
//	weather.cache.lookups    counter, by cache and result (hit or miss)
//	weather.lookup_log.entries  counter, by result (written, failed, or dropped)
func NewInstruments(
	meter metric.Meter, tracer trace.Tracer, logger *slog.Logger, healthReporter HealthReporter,
) (*Instruments, error) {
	lookupCounter, counterErr := meter.Int64Counter("weather.lookups",
		metric.WithDescription("Weather lookups by outcome."),
		metric.WithUnit("{lookup}"))
	lookupDuration, histogramErr := meter.Float64Histogram("weather.lookup.duration",
		metric.WithDescription("Time to answer a weather lookup, including upstream calls."),
		metric.WithUnit("s"),
		// Seconds. A lookup is two upstream calls, so the buckets run from fast answers up to
		// the default 5s upstream timeout and beyond.
		metric.WithExplicitBucketBoundaries(0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10))
	retryCounter, retryErr := meter.Int64Counter("upstream.retries",
		metric.WithDescription("Upstream requests retried after a transient failure."),
		metric.WithUnit("{retry}"))
	_, gaugeErr := meter.Int64ObservableGauge("dependency.up",
		metric.WithDescription("1 when the dependency's latest health status is up, else 0."),
		metric.WithInt64Callback(func(_ context.Context, observer metric.Int64Observer) error {
			for name, result := range healthReporter.Report().Dependencies {
				isUp := int64(0)
				if result.Status == health.StatusUp {
					isUp = 1
				}
				observer.Observe(isUp, metric.WithAttributes(attribute.String("dependency", name)))
			}
			return nil
		}))
	cacheLookups, cacheErr := meter.Int64Counter("weather.cache.lookups",
		metric.WithDescription("Cache lookups by cache and result; a miss calls the provider."),
		metric.WithUnit("{lookup}"))
	lookupLog, lookupLogErr := meter.Int64Counter("weather.lookup_log.entries",
		metric.WithDescription("Lookup responses logged to the database, by result."),
		metric.WithUnit("{entry}"))
	if err := errors.Join(counterErr, histogramErr, retryErr, gaugeErr, cacheErr,
		lookupLogErr); err != nil {
		return nil, fmt.Errorf("create domain instruments: %w", err)
	}

	return &Instruments{
		tracer:         tracer,
		logger:         logger,
		lookupCounter:  lookupCounter,
		lookupDuration: lookupDuration,
		retryCounter:   retryCounter,
		cacheLookups:   cacheLookups,
		lookupLog:      lookupLog,
	}, nil
}

// RecordRetry counts and logs one retry. Its signature matches retry.Observer.
func (instruments *Instruments) RecordRetry(
	ctx context.Context, request *http.Request, nextAttempt int, reason string,
) {
	instruments.retryCounter.Add(ctx, 1, metric.WithAttributes(
		attribute.String("server.address", request.URL.Hostname()),
		attribute.String("reason", reason)))
	instruments.logger.InfoContext(ctx, "retrying upstream request",
		slog.String("host", request.URL.Host),
		slog.String("path", request.URL.Path),
		slog.Int("next_attempt", nextAttempt),
		slog.String("reason", reason))
}

// Cache lookup results.
const (
	cacheResultHit  = "hit"
	cacheResultMiss = "miss"
)

// RecordCacheLookup counts one cache lookup. Its signature matches cache.LookupRecorder.
func (instruments *Instruments) RecordCacheLookup(ctx context.Context, cacheName string, hit bool) {
	result := cacheResultMiss
	if hit {
		result = cacheResultHit
	}
	instruments.cacheLookups.Add(ctx, 1, metric.WithAttributes(
		attribute.String("cache", cacheName), attribute.String("result", result)))
}

// RecordLookupLog counts one logged response by result. Its signature matches
// lookuplog.Recorder.
func (instruments *Instruments) RecordLookupLog(ctx context.Context, result string) {
	instruments.lookupLog.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

// InstrumentedWeatherLooker decorates a WeatherLooker with a span, outcome metrics, and
// failure logs, so the domain code stays free of telemetry concerns.
type InstrumentedWeatherLooker struct {
	next        WeatherLooker
	instruments *Instruments
}

var _ WeatherLooker = (*InstrumentedWeatherLooker)(nil)

// InstrumentLooker wraps next. Server-side failures are logged with their full error, which
// API responses leave out.
func (instruments *Instruments) InstrumentLooker(next WeatherLooker) *InstrumentedWeatherLooker {
	return &InstrumentedWeatherLooker{next: next, instruments: instruments}
}

// Lookup calls the wrapped looker inside a span and records its outcome and duration.
func (looker *InstrumentedWeatherLooker) Lookup(
	ctx context.Context, location string,
) (weather.Report, error) {
	instruments := looker.instruments
	ctx, span := instruments.tracer.Start(ctx, "weather.Lookup",
		trace.WithAttributes(attribute.String("weather.location.query", location)))
	defer span.End()

	startedAt := time.Now()
	report, err := looker.next.Lookup(ctx, location)
	elapsedSeconds := time.Since(startedAt).Seconds()

	outcome := ClassifyLookupError(err)
	outcomeAttributes := metric.WithAttributes(outcomeAttributeKey.String(outcome))
	instruments.lookupCounter.Add(ctx, 1, outcomeAttributes)
	instruments.lookupDuration.Record(ctx, elapsedSeconds, outcomeAttributes)

	span.SetAttributes(outcomeAttributeKey.String(outcome))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, outcome)
	}
	if isServerSideOutcome(outcome) {
		instruments.logger.WarnContext(ctx, "weather lookup failed",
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

// LogHealthTransition returns a health.Options.OnTransition callback that logs a dependency
// going down at Warn and coming back at Info.
func LogHealthTransition(
	logger *slog.Logger,
) func(ctx context.Context, name string, from, to health.Status, err error) {
	return func(ctx context.Context, name string, from, to health.Status, err error) {
		attributes := []slog.Attr{
			slog.String("dependency", name),
			slog.String("from", string(from)),
			slog.String("to", string(to)),
		}
		level := slog.LevelInfo
		if to == health.StatusDown {
			level = slog.LevelWarn
			attributes = append(attributes, slog.String("error", err.Error()))
		}
		logger.LogAttrs(ctx, level, "dependency health changed", attributes...)
	}
}
