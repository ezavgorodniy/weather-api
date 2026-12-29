//go:build e2e

// Package e2e holds black-box tests that drive a running weather-api over HTTP.
// Run them through scripts/e2e.sh, which starts the service and, unless E2E_LIVE=1, the
// stub upstream in test/e2e/stubupstream.
package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// Environment variables set by scripts/e2e.sh.
const (
	envBaseURL = "E2E_BASE_URL"
	envLive    = "E2E_LIVE"
)

// requestTimeout bounds each test request; the slowest case waits for the service's
// upstream timeout.
const requestTimeout = 10 * time.Second

// Plausible surface temperature bounds for a live reading, in degrees Celsius.
const (
	minimumPlausibleTemperature = -90
	maximumPlausibleTemperature = 60
)

type weatherBody struct {
	Location struct {
		Name    string `json:"name"`
		Country string `json:"country"`
	} `json:"location"`
	Current struct {
		ObservedAt         time.Time `json:"observed_at"`
		TemperatureCelsius float64   `json:"temperature_celsius"`
		Description        string    `json:"description"`
	} `json:"current"`
}

type errorBody struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

func baseURL(t *testing.T) string {
	t.Helper()
	value := os.Getenv(envBaseURL)
	if value == "" {
		t.Fatalf("%s is not set; run the suite through scripts/e2e.sh", envBaseURL)
	}
	return value
}

func isLive() bool {
	return os.Getenv(envLive) == "1"
}

// skipWhenLive skips tests that depend on the stub's scripted failures.
func skipWhenLive(t *testing.T) {
	t.Helper()
	if isLive() {
		t.Skip("needs the stub upstream's scripted failures")
	}
}

// send performs method on path and returns the status code and body.
func send(t *testing.T, method, path string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, baseURL(t)+path, http.NoBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	response, err := (&http.Client{Timeout: requestTimeout}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return response.StatusCode, body
}

func decode(t *testing.T, body []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(body, target); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
}

func TestHealth(t *testing.T) {
	statusCode, body := send(t, http.MethodGet, "/health")
	if statusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", statusCode, body)
	}
}

func TestReady(t *testing.T) {
	statusCode, body := send(t, http.MethodGet, "/ready")
	if statusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", statusCode, body)
	}
}

func TestMetricsExposeLookupsAndHTTPTelemetry(t *testing.T) {
	// Make sure at least one lookup has been recorded, whatever the test order.
	send(t, http.MethodGet, "/weather/London")

	statusCode, body := send(t, http.MethodGet, "/metrics")
	if statusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", statusCode)
	}
	for _, wantMetric := range []string{
		`weather_lookups_total{outcome="success"`,
		`weather_lookup_duration_seconds_bucket`,
		`http_server_request_duration_seconds_bucket`,
		`http_route="/weather/{location}"`,
		`http_client_request_duration_seconds_bucket`,
		`go_goroutines`,
	} {
		if !strings.Contains(string(body), wantMetric) {
			t.Errorf("/metrics does not contain %q", wantMetric)
		}
	}
}

func TestWeatherForKnownCity(t *testing.T) {
	statusCode, body := send(t, http.MethodGet, "/weather/London")
	if statusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", statusCode, body)
	}

	var weather weatherBody
	decode(t, body, &weather)
	if weather.Location.Name != "London" || weather.Location.Country != "United Kingdom" {
		t.Errorf("location = %+v, want London, United Kingdom", weather.Location)
	}
	temperature := weather.Current.TemperatureCelsius
	if temperature < minimumPlausibleTemperature || temperature > maximumPlausibleTemperature {
		t.Errorf("temperature %v°C is implausible", temperature)
	}
	if weather.Current.ObservedAt.IsZero() || weather.Current.Description == "" {
		t.Errorf("current = %+v, want an observation time and description", weather.Current)
	}
}

func TestWeatherErrors(t *testing.T) {
	testCases := []struct {
		name           string
		method         string
		path           string
		stubOnly       bool
		wantStatusCode int
		wantErrorCode  string
	}{
		{
			name: "unknown place", method: http.MethodGet, path: "/weather/zzqqxxnotaplace",
			wantStatusCode: http.StatusNotFound, wantErrorCode: "location_not_found",
		},
		{
			name: "blank location", method: http.MethodGet, path: "/weather/%20%20",
			wantStatusCode: http.StatusBadRequest, wantErrorCode: "invalid_location",
		},
		{
			name: "forecast outage", method: http.MethodGet, path: "/weather/Brokenville",
			stubOnly: true, wantStatusCode: http.StatusBadGateway,
			wantErrorCode: "upstream_unavailable",
		},
		{
			name: "geocoding outage", method: http.MethodGet, path: "/weather/Geobroken",
			stubOnly: true, wantStatusCode: http.StatusBadGateway,
			wantErrorCode: "upstream_unavailable",
		},
		{
			name: "slow forecast", method: http.MethodGet, path: "/weather/Slowtown",
			stubOnly: true, wantStatusCode: http.StatusGatewayTimeout,
			wantErrorCode: "upstream_timeout",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.stubOnly {
				skipWhenLive(t)
			}
			statusCode, body := send(t, testCase.method, testCase.path)
			if statusCode != testCase.wantStatusCode {
				t.Fatalf("status = %d, want %d; body = %s",
					statusCode, testCase.wantStatusCode, body)
			}
			var errorResponse errorBody
			decode(t, body, &errorResponse)
			if errorResponse.Error.Code != testCase.wantErrorCode {
				t.Errorf("error code = %q, want %q", errorResponse.Error.Code, testCase.wantErrorCode)
			}
		})
	}
}

func TestTransientUpstreamFailureIsRetried(t *testing.T) {
	skipWhenLive(t)

	statusCode, body := send(t, http.MethodGet, "/weather/Flakytown")
	if statusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 after a retry; body = %s", statusCode, body)
	}

	_, metrics := send(t, http.MethodGet, "/metrics")
	if !strings.Contains(string(metrics), `upstream_retries_total{reason="status_503"`) {
		t.Error("/metrics does not count the retry")
	}
}

func TestWrongMethodIsRejected(t *testing.T) {
	statusCode, _ := send(t, http.MethodPost, "/weather/London")
	if statusCode != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", statusCode)
	}
}
