package observability

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Purposes of upstream traffic. Health probes are counted apart from lookups because they cost
// requests too, at a steady rate whatever the load.
const (
	PurposeLookup      = "lookup"
	PurposeHealthProbe = "health_probe"
)

// Results of one upstream HTTP request, a fixed set so the metric's cardinality is bounded
// whatever status codes the upstream sends.
const (
	requestResultSuccess          = "success"
	requestResultRateLimited      = "rate_limited"
	requestResultServerError      = "server_error"
	requestResultClientError      = "client_error"
	requestResultUnexpectedStatus = "unexpected_status"
	requestResultTimeout          = "timeout"
	requestResultCanceled         = "canceled"
	requestResultTransportError   = "transport_error"
)

// UpstreamMetrics counts the service's use of the upstream API at two levels: calls, which
// are what the service asked for, and requests, which are what it sent, retries and health
// probes included. Requests are what a provider that charges per request bills.
type UpstreamMetrics struct {
	calls        metric.Int64Counter
	callDuration metric.Float64Histogram
	requests     metric.Int64Counter
}

// NewUpstreamMetrics creates the upstream metrics:
//
//	upstream.calls          counter, by endpoint, purpose, and outcome
//	upstream.call.duration  histogram in seconds, by endpoint, purpose, and outcome
//	upstream.requests       counter, by server.address, purpose, and result
func NewUpstreamMetrics(meter metric.Meter) (*UpstreamMetrics, error) {
	calls, callsErr := meter.Int64Counter("upstream.calls",
		metric.WithDescription("Calls to an upstream endpoint by outcome, after retries."),
		metric.WithUnit("{call}"))
	callDuration, durationErr := meter.Float64Histogram("upstream.call.duration",
		metric.WithDescription("Time per upstream call, including retries and backoff."),
		metric.WithUnit("s"),
		// Seconds, from a fast answer up to the default 5s upstream timeout and beyond.
		metric.WithExplicitBucketBoundaries(0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10))
	requests, requestsErr := meter.Int64Counter("upstream.requests",
		metric.WithDescription("HTTP requests sent upstream by result, one per try."),
		metric.WithUnit("{request}"))
	if err := errors.Join(callsErr, durationErr, requestsErr); err != nil {
		return nil, fmt.Errorf("create upstream instruments: %w", err)
	}
	return &UpstreamMetrics{calls: calls, callDuration: callDuration, requests: requests}, nil
}

// CallRecorder returns a function that records calls made for purpose. Its signature matches
// openmeteo.CallRecorder.
func (upstreamMetrics *UpstreamMetrics) CallRecorder(
	purpose string,
) func(ctx context.Context, endpoint, outcome string, duration time.Duration) {
	return func(ctx context.Context, endpoint, outcome string, duration time.Duration) {
		attributes := metric.WithAttributes(
			attribute.String("endpoint", endpoint),
			attribute.String("purpose", purpose),
			outcomeAttributeKey.String(outcome))
		upstreamMetrics.calls.Add(ctx, 1, attributes)
		upstreamMetrics.callDuration.Record(ctx, duration.Seconds(), attributes)
	}
}

// CountRequests wraps next so every request it sends is counted for purpose. Place it below
// any retries, so each try is counted.
func (upstreamMetrics *UpstreamMetrics) CountRequests(
	next http.RoundTripper, purpose string,
) http.RoundTripper {
	return &countingTransport{next: next, purpose: purpose, requests: upstreamMetrics.requests}
}

// countingTransport counts the requests it sends.
type countingTransport struct {
	next     http.RoundTripper
	purpose  string
	requests metric.Int64Counter
}

var _ http.RoundTripper = (*countingTransport)(nil)

func (transport *countingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := transport.next.RoundTrip(request)
	transport.requests.Add(request.Context(), 1, metric.WithAttributes(
		attribute.String("server.address", request.URL.Hostname()),
		attribute.String("purpose", transport.purpose),
		attribute.String("result", requestResult(response, err))))
	return response, err
}

// requestResult names the result of one request that returned response or err.
func requestResult(response *http.Response, err error) string {
	if err != nil {
		var networkError net.Error
		switch {
		case errors.Is(err, context.Canceled):
			return requestResultCanceled
		case errors.Is(err, context.DeadlineExceeded) ||
			(errors.As(err, &networkError) && networkError.Timeout()):
			return requestResultTimeout
		default:
			return requestResultTransportError
		}
	}
	switch statusCode := response.StatusCode; {
	case statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices:
		return requestResultSuccess
	case statusCode == http.StatusTooManyRequests:
		return requestResultRateLimited
	case statusCode >= http.StatusInternalServerError:
		return requestResultServerError
	case statusCode >= http.StatusBadRequest:
		return requestResultClientError
	default:
		return requestResultUnexpectedStatus
	}
}
