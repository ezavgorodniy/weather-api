// Package retry retries idempotent HTTP requests that fail transiently. It adapts
// github.com/failsafe-go/failsafe-go to the retry policy in ADR 0003: which requests and
// failures are retried, a timeout per attempt, and a callback for each retry.
package retry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/failsafehttp"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/failsafe-go/failsafe-go/timeout"
)

// Reasons an attempt is retried, reported to the Observer. They are a fixed set so metrics
// labelled with them have bounded cardinality.
const (
	ReasonTransportError = "transport_error"
	ReasonAttemptTimeout = "attempt_timeout"
	// reasonStatusPrefix is followed by the status code, such as "status_503".
	reasonStatusPrefix = "status_"
)

// jitterFactor spreads each backoff delay randomly by up to half its length either way, so
// clients that failed together do not retry together.
const jitterFactor = 0.5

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

// Transport retries requests sent through it according to a Policy.
type Transport struct {
	next     http.RoundTripper
	policy   Policy
	observer Observer
}

var _ http.RoundTripper = (*Transport)(nil)

// NewTransport returns a Transport that sends each try through next.
func NewTransport(next http.RoundTripper, policy Policy, observer Observer) *Transport {
	return &Transport{next: next, policy: policy, observer: observer}
}

// RoundTrip sends request, retrying transient failures. It returns the last response or
// error when attempts run out, so callers see the same failure they would without retries.
// Each try runs under its own deadline; a try that exceeds it fails with an error wrapping
// context.DeadlineExceeded, as an expired request context would.
func (transport *Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !isRetryable(request) {
		return transport.next.RoundTrip(request)
	}

	// The policies are built per request so the retry listener can report which request it
	// retried; building them allocates a few small structs.
	retryPolicy := retrypolicy.NewBuilder[*http.Response]().
		HandleIf(isTransient).
		WithMaxAttempts(transport.policy.MaxAttempts).
		WithBackoff(transport.policy.BaseDelay, transport.policy.MaxDelay).
		WithJitterFactor(jitterFactor).
		ReturnLastFailure().
		// OnRetryScheduled fires before the backoff, as a retry is decided, rather than after
		// it, so a retry is reported even if the caller gives up while waiting.
		OnRetryScheduled(func(event failsafe.ExecutionScheduledEvent[*http.Response]) {
			// Only the status code is read; failsafe drains and closes the failed attempt's body.
			lastResponse := event.LastResult() //nolint:bodyclose // Closed by failsafe.
			transport.observer(request.Context(), request, event.Attempts()+1,
				retryReason(lastResponse, event.LastError()))
		}).
		Build()
	attemptTimeout := timeout.New[*http.Response](transport.policy.AttemptTimeout)

	// The retry policy is outermost, so the timeout applies to each attempt.
	response, err := failsafehttp.NewRoundTripper(transport.next, retryPolicy, attemptTimeout).
		RoundTrip(request)
	if errors.Is(err, timeout.ErrExceeded) {
		err = fmt.Errorf("%w: %w", err, context.DeadlineExceeded)
	}
	return response, err
}

// isRetryable allows only requests that are safe to send twice and can be resent as-is.
func isRetryable(request *http.Request) bool {
	isIdempotent := request.Method == http.MethodGet || request.Method == http.MethodHead
	hasNoBody := request.Body == nil || request.Body == http.NoBody
	return isIdempotent && hasNoBody
}

// isTransient reports whether an attempt's outcome is worth retrying: any transport error or
// timeout, and the server errors that usually clear up. 429 is not retried: backing off on
// the vendor's request is rate limiting, which ADR 0003 leaves out.
func isTransient(response *http.Response, err error) bool {
	if err != nil {
		return true
	}
	switch response.StatusCode {
	case http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// retryReason names why an attempt failed, for the Observer.
func retryReason(response *http.Response, err error) string {
	switch {
	case errors.Is(err, timeout.ErrExceeded), errors.Is(err, context.DeadlineExceeded):
		return ReasonAttemptTimeout
	case err != nil:
		return ReasonTransportError
	default:
		return reasonStatusPrefix + strconv.Itoa(response.StatusCode)
	}
}
