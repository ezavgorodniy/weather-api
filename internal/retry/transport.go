// Package retry retries idempotent HTTP requests that fail transiently, with exponential
// backoff and full jitter.
package retry

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// Reasons an attempt is retried, reported to the Observer. They are a fixed set so metrics
// labelled with them have bounded cardinality.
const (
	ReasonTransportError = "transport_error"
	ReasonAttemptTimeout = "attempt_timeout"
	// reasonStatusPrefix is followed by the status code, such as "status_503".
	reasonStatusPrefix = "status_"
)

// maxDrainBytes caps how much of a failed response is read before retrying.
const maxDrainBytes = 64 << 10

// Policy bounds how a request is retried.
type Policy struct {
	// MaxAttempts is the total number of tries, including the first. 1 disables retries.
	MaxAttempts int
	// AttemptTimeout bounds each try, so one hung connection does not use the whole budget.
	AttemptTimeout time.Duration
	// BaseDelay is the backoff before the second try; it doubles for each later try.
	BaseDelay time.Duration
	// MaxDelay caps the backoff.
	MaxDelay time.Duration
}

// Observer is told about every retry: the request, the attempt about to be made (2 for the
// first retry), and why the previous attempt failed.
type Observer func(ctx context.Context, request *http.Request, nextAttempt int, reason string)

// JitterFunc returns a random duration in [0, maximum]. Tests substitute a fixed one.
type JitterFunc func(maximum time.Duration) time.Duration

// FullJitter spreads retries uniformly over [0, maximum], so clients that failed together do
// not retry together.
func FullJitter(maximum time.Duration) time.Duration {
	return rand.N(maximum + 1) //nolint:gosec // G404: jitter needs spread, not secrecy.
}

// Transport retries requests sent through it according to a Policy.
type Transport struct {
	next     http.RoundTripper
	policy   Policy
	observer Observer
	jitter   JitterFunc
}

var _ http.RoundTripper = (*Transport)(nil)

// NewTransport returns a Transport that sends each try through next.
func NewTransport(
	next http.RoundTripper, policy Policy, observer Observer, jitter JitterFunc,
) *Transport {
	return &Transport{next: next, policy: policy, observer: observer, jitter: jitter}
}

// RoundTrip sends request, retrying transient failures. It returns the last response or
// error when attempts run out, so callers see the same failure they would without retries.
func (transport *Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !isRetryable(request) {
		return transport.next.RoundTrip(request)
	}

	for attempt := 1; ; attempt++ {
		response, err := transport.attempt(request)
		reason, shouldRetry := retryReason(response, err)
		isLastAttempt := attempt >= transport.policy.MaxAttempts
		if !shouldRetry || isLastAttempt || request.Context().Err() != nil {
			return response, err
		}

		if response != nil {
			// Drain a bounded amount so the connection can usually be reused. A longer body is
			// abandoned rather than read until the attempt deadline.
			_, _ = io.CopyN(io.Discard, response.Body, maxDrainBytes)
			_ = response.Body.Close()
		}
		transport.observer(request.Context(), request, attempt+1, reason)

		if err := transport.wait(request.Context(), attempt); err != nil {
			return nil, err
		}
	}
}

// attempt sends one try under its own deadline. The deadline must outlive RoundTrip, because
// the caller reads the body afterwards, so it is released when the body is closed.
func (transport *Transport) attempt(request *http.Request) (*http.Response, error) {
	attemptContext, cancelAttempt := context.WithTimeout(
		request.Context(), transport.policy.AttemptTimeout)
	response, err := transport.next.RoundTrip(request.WithContext(attemptContext))
	if err != nil {
		cancelAttempt()
		return nil, err
	}
	response.Body = &cancelOnCloseBody{ReadCloser: response.Body, cancel: cancelAttempt}
	return response, nil
}

// wait sleeps for the backoff after attempt, or returns early when ctx is done.
func (transport *Transport) wait(ctx context.Context, attempt int) error {
	timer := time.NewTimer(transport.jitter(transport.backoff(attempt)))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// backoff is BaseDelay doubled for each attempt after the first, capped at MaxDelay.
func (transport *Transport) backoff(attempt int) time.Duration {
	delay := transport.policy.BaseDelay
	for range attempt - 1 {
		delay *= 2
		if delay >= transport.policy.MaxDelay {
			return transport.policy.MaxDelay
		}
	}
	return min(delay, transport.policy.MaxDelay)
}

// isRetryable allows only requests that are safe to send twice and can be resent as-is.
func isRetryable(request *http.Request) bool {
	isIdempotent := request.Method == http.MethodGet || request.Method == http.MethodHead
	hasNoBody := request.Body == nil || request.Body == http.NoBody
	return isIdempotent && hasNoBody
}

// retryReason reports whether a try's outcome is transient, and why.
func retryReason(response *http.Response, err error) (string, bool) {
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return ReasonAttemptTimeout, true
		}
		return ReasonTransportError, true
	}
	switch response.StatusCode {
	case http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return reasonStatusPrefix + strconv.Itoa(response.StatusCode), true
	default:
		return "", false
	}
}

// cancelOnCloseBody releases an attempt's context once the body is closed.
type cancelOnCloseBody struct {
	io.ReadCloser

	cancel context.CancelFunc
}

func (body *cancelOnCloseBody) Close() error {
	err := body.ReadCloser.Close()
	body.cancel()
	return err
}
