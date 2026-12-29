package retry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// scriptedTransport answers each try with the next entry of a script and records the tries.
type scriptedTransport struct {
	mutex    sync.Mutex
	script   []scriptedAnswer
	requests []*http.Request
}

type scriptedAnswer struct {
	statusCode int
	err        error
	// waitForCancel makes the try block until its context ends, like a hung upstream.
	waitForCancel bool
}

func (transport *scriptedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.mutex.Lock()
	answer := transport.script[min(len(transport.requests), len(transport.script)-1)]
	transport.requests = append(transport.requests, request)
	transport.mutex.Unlock()

	if answer.waitForCancel {
		<-request.Context().Done()
		return nil, request.Context().Err()
	}
	if answer.err != nil {
		return nil, answer.err
	}
	return &http.Response{
		StatusCode: answer.statusCode,
		Body:       io.NopCloser(strings.NewReader("body")),
	}, nil
}

func (transport *scriptedTransport) attempts() int {
	transport.mutex.Lock()
	defer transport.mutex.Unlock()
	return len(transport.requests)
}

// retryLog records Observer calls.
type retryLog struct {
	mutex   sync.Mutex
	reasons []string
}

func (log *retryLog) observe(_ context.Context, _ *http.Request, _ int, reason string) {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	log.reasons = append(log.reasons, reason)
}

func noJitter(time.Duration) time.Duration { return 0 }

func testPolicy() Policy {
	return Policy{
		MaxAttempts:    3,
		AttemptTimeout: time.Second,
		BaseDelay:      time.Millisecond,
		MaxDelay:       10 * time.Millisecond,
	}
}

// outcome is what one RoundTrip produced, with the body already read and closed.
type outcome struct {
	statusCode int
	body       string
	err        error
}

func send(t *testing.T, transport http.RoundTripper, request *http.Request) outcome {
	t.Helper()
	response, err := transport.RoundTrip(request)
	if err != nil {
		return outcome{err: err}
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	return outcome{statusCode: response.StatusCode, body: string(body), err: err}
}

func newGet(t *testing.T) *http.Request {
	t.Helper()
	return httptest.NewRequest(http.MethodGet, "https://upstream.test/v1/forecast", nil)
}

func TestRetriesTransientFailuresUntilSuccess(t *testing.T) {
	upstream := &scriptedTransport{script: []scriptedAnswer{
		{err: errors.New("connection reset")},
		{statusCode: http.StatusServiceUnavailable},
		{statusCode: http.StatusOK},
	}}
	observed := &retryLog{}
	transport := NewTransport(upstream, testPolicy(), observed.observe, noJitter)

	result := send(t, transport, newGet(t))
	if result.err != nil || result.statusCode != http.StatusOK {
		t.Fatalf("RoundTrip() = %+v; want 200", result)
	}
	if result.body != "body" {
		t.Errorf("body = %q; want the final response's body readable after return", result.body)
	}
	if upstream.attempts() != 3 {
		t.Errorf("attempts = %d, want 3", upstream.attempts())
	}
	wantReasons := []string{ReasonTransportError, "status_503"}
	if !slices.Equal(observed.reasons, wantReasons) {
		t.Errorf("reasons = %v, want %v", observed.reasons, wantReasons)
	}
}

func TestReturnsLastFailureWhenAttemptsRunOut(t *testing.T) {
	upstream := &scriptedTransport{script: []scriptedAnswer{{statusCode: http.StatusBadGateway}}}
	transport := NewTransport(upstream, testPolicy(), (&retryLog{}).observe, noJitter)

	result := send(t, transport, newGet(t))
	if result.err != nil || result.statusCode != http.StatusBadGateway {
		t.Errorf("RoundTrip() = %+v; want the final 502", result)
	}
	if upstream.attempts() != testPolicy().MaxAttempts {
		t.Errorf("attempts = %d, want %d", upstream.attempts(), testPolicy().MaxAttempts)
	}
}

func TestDoesNotRetryNonTransientStatuses(t *testing.T) {
	for _, statusCode := range []int{
		http.StatusOK, http.StatusBadRequest, http.StatusNotFound, http.StatusTooManyRequests,
		http.StatusNotImplemented,
	} {
		upstream := &scriptedTransport{script: []scriptedAnswer{{statusCode: statusCode}}}
		transport := NewTransport(upstream, testPolicy(), (&retryLog{}).observe, noJitter)

		result := send(t, transport, newGet(t))
		if result.statusCode != statusCode || upstream.attempts() != 1 {
			t.Errorf("status %d: got %d after %d attempts, want one attempt",
				statusCode, result.statusCode, upstream.attempts())
		}
	}
}

func TestDoesNotRetryUnsafeRequests(t *testing.T) {
	requests := map[string]*http.Request{
		"POST": httptest.NewRequest(http.MethodPost, "https://upstream.test/", nil),
		"GET with body": httptest.NewRequest(
			http.MethodGet, "https://upstream.test/", strings.NewReader("payload")),
	}
	for name, request := range requests {
		upstream := &scriptedTransport{script: []scriptedAnswer{{statusCode: http.StatusBadGateway}}}
		transport := NewTransport(upstream, testPolicy(), (&retryLog{}).observe, noJitter)

		send(t, transport, request)
		if upstream.attempts() != 1 {
			t.Errorf("%s: attempts = %d, want 1", name, upstream.attempts())
		}
	}
}

func TestRetriesHungAttemptAfterAttemptTimeout(t *testing.T) {
	upstream := &scriptedTransport{script: []scriptedAnswer{
		{waitForCancel: true},
		{statusCode: http.StatusOK},
	}}
	policy := testPolicy()
	policy.AttemptTimeout = 20 * time.Millisecond
	observed := &retryLog{}
	transport := NewTransport(upstream, policy, observed.observe, noJitter)

	result := send(t, transport, newGet(t))
	if result.err != nil || result.statusCode != http.StatusOK {
		t.Fatalf("RoundTrip() = %+v; want 200 on the second attempt", result)
	}
	if !slices.Equal(observed.reasons, []string{ReasonAttemptTimeout}) {
		t.Errorf("reasons = %v, want [%s]", observed.reasons, ReasonAttemptTimeout)
	}
}

func TestStopsWhenCallerContextEnds(t *testing.T) {
	t.Run("during an attempt", func(t *testing.T) {
		upstream := &scriptedTransport{script: []scriptedAnswer{{waitForCancel: true}}}
		transport := NewTransport(upstream, testPolicy(), (&retryLog{}).observe, noJitter)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		err := send(t, transport, newGet(t).WithContext(ctx)).err
		if !errors.Is(err, context.DeadlineExceeded) || upstream.attempts() != 1 {
			t.Errorf("err = %v after %d attempts, want the deadline after one attempt",
				err, upstream.attempts())
		}
	})

	t.Run("during backoff", func(t *testing.T) {
		upstream := &scriptedTransport{script: []scriptedAnswer{{statusCode: http.StatusBadGateway}}}
		policy := testPolicy()
		policy.BaseDelay = time.Hour
		policy.MaxDelay = time.Hour
		ctx, cancel := context.WithCancel(context.Background())
		cancelOnRetry := func(context.Context, *http.Request, int, string) { cancel() }
		transport := NewTransport(upstream, policy, cancelOnRetry, FullJitter)

		err := send(t, transport, newGet(t).WithContext(ctx)).err
		if !errors.Is(err, context.Canceled) || upstream.attempts() != 1 {
			t.Errorf("err = %v after %d attempts, want cancellation during backoff",
				err, upstream.attempts())
		}
	})
}

func TestBackoffDoublesUpToMaximum(t *testing.T) {
	transport := NewTransport(nil, Policy{
		BaseDelay: 100 * time.Millisecond,
		MaxDelay:  time.Second,
	}, nil, nil)

	want := map[int]time.Duration{
		1: 100 * time.Millisecond,
		2: 200 * time.Millisecond,
		4: 800 * time.Millisecond,
		5: time.Second,
		9: time.Second,
	}
	for attempt, wantDelay := range want {
		if delay := transport.backoff(attempt); delay != wantDelay {
			t.Errorf("backoff(%d) = %s, want %s", attempt, delay, wantDelay)
		}
	}

	cappedBase := NewTransport(nil, Policy{BaseDelay: time.Second, MaxDelay: time.Millisecond},
		nil, nil)
	if delay := cappedBase.backoff(1); delay != time.Millisecond {
		t.Errorf("backoff with base above maximum = %s, want the maximum", delay)
	}
}

func TestFullJitterStaysInRange(t *testing.T) {
	for range 100 {
		if delay := FullJitter(10 * time.Millisecond); delay < 0 || delay > 10*time.Millisecond {
			t.Fatalf("FullJitter() = %s, want within [0, 10ms]", delay)
		}
	}
	if delay := FullJitter(0); delay != 0 {
		t.Errorf("FullJitter(0) = %s, want 0", delay)
	}
}
