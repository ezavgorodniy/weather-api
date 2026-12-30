package observability

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestUpstreamMetrics(t *testing.T, telemetry *Telemetry) *UpstreamMetrics {
	t.Helper()
	upstreamMetrics, err := NewUpstreamMetrics(telemetry.Meter())
	if err != nil {
		t.Fatalf("NewUpstreamMetrics() error = %v", err)
	}
	return upstreamMetrics
}

func TestNewUpstreamMetricsReportsInstrumentErrors(t *testing.T) {
	_, err := NewUpstreamMetrics(failingMeter{})
	if err == nil || !strings.Contains(err.Error(), "counter refused") {
		t.Errorf("NewUpstreamMetrics() error = %v, want the instrument error", err)
	}
}

func TestCallRecorderCountsCallsAndTheirDuration(t *testing.T) {
	telemetry := newTestTelemetry(t, nil)
	recordCall := newTestUpstreamMetrics(t, telemetry).CallRecorder(PurposeLookup)

	recordCall(context.Background(), "forecast", "server_error", 1500*time.Millisecond)
	recordCall(context.Background(), "forecast", "server_error", 500*time.Millisecond)

	assertContains(t, scrape(t, telemetry),
		`upstream_calls_total{endpoint="forecast",outcome="server_error",purpose="lookup"} 2`,
		`upstream_call_duration_seconds_count{endpoint="forecast",outcome="server_error",`+
			`purpose="lookup"} 2`,
		`upstream_call_duration_seconds_sum{endpoint="forecast",outcome="server_error",`+
			`purpose="lookup"} 2`)
}

func TestCountRequestsCountsEveryRequestByResult(t *testing.T) {
	timeoutError := &timeoutNetError{}
	testCases := []struct {
		name       string
		transport  roundTripperFunc
		wantResult string
	}{
		{"success", respondWith(http.StatusOK), requestResultSuccess},
		{"rate limited", respondWith(http.StatusTooManyRequests), requestResultRateLimited},
		{"server error", respondWith(http.StatusBadGateway), requestResultServerError},
		{"client error", respondWith(http.StatusNotFound), requestResultClientError},
		{"redirect", respondWith(http.StatusFound), requestResultUnexpectedStatus},
		{"deadline", failWith(context.DeadlineExceeded), requestResultTimeout},
		{"network timeout", failWith(timeoutError), requestResultTimeout},
		{"cancelled", failWith(context.Canceled), requestResultCanceled},
		{"connection refused", failWith(errors.New("connection refused")),
			requestResultTransportError},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			telemetry := newTestTelemetry(t, nil)
			transport := newTestUpstreamMetrics(t, telemetry).
				CountRequests(testCase.transport, PurposeHealthProbe)

			request := httptest.NewRequest(http.MethodGet,
				"https://api.open-meteo.com/v1/forecast", nil)
			response, _ := transport.RoundTrip(request)
			if response != nil {
				_ = response.Body.Close()
			}

			assertContains(t, scrape(t, telemetry),
				`upstream_requests_total{purpose="health_probe",result="`+testCase.wantResult+
					`",server_address="api.open-meteo.com"} 1`)
		})
	}
}

func failWith(err error) roundTripperFunc {
	return func(*http.Request) (*http.Response, error) { return nil, err }
}

// timeoutNetError is a net.Error that reports a timeout, as a dial or read timeout does.
type timeoutNetError struct{}

func (*timeoutNetError) Error() string   { return "i/o timeout" }
func (*timeoutNetError) Timeout() bool   { return true }
func (*timeoutNetError) Temporary() bool { return true }
