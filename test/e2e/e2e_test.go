//go:build e2e

// Package e2e holds black-box tests that drive a running weather-api over HTTP.
// Run them through scripts/e2e.sh, which starts the service and, unless E2E_LIVE=1, the
// stub upstream in test/e2e/stubupstream.
package e2e

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	// Registers the "mysql" driver for reading the lookup log back.
	_ "github.com/go-sql-driver/mysql"
)

// Environment variables set by scripts/e2e.sh.
const (
	envBaseURL          = "E2E_BASE_URL"
	envUnhealthyBaseURL = "E2E_UNHEALTHY_BASE_URL"
	envMySQLDSN         = "E2E_MYSQL_DSN"
	envLive             = "E2E_LIVE"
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

// requiredEnvironment returns the value of key, failing the test when it is unset.
func requiredEnvironment(t *testing.T, key string) string {
	t.Helper()
	value := os.Getenv(key)
	if value == "" {
		t.Fatalf("%s is not set; run the suite through scripts/e2e.sh", key)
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

// send performs method on path against the healthy service.
func send(t *testing.T, method, path string) (int, []byte) {
	t.Helper()
	return sendTo(t, requiredEnvironment(t, envBaseURL), method, path)
}

// sendTo performs method on path against baseURL and returns the status code and body.
func sendTo(t *testing.T, baseURL, method, path string) (int, []byte) {
	t.Helper()
	return sendWithRequestID(t, baseURL, method, path, "")
}

// sendWithRequestID is sendTo with an X-Request-ID header, when requestID is not empty.
func sendWithRequestID(t *testing.T, baseURL, method, path, requestID string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, baseURL+path, http.NoBody)
	if requestID != "" {
		request.Header.Set("X-Request-ID", requestID)
	}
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
	assertMatchesSpecification(t, request, response, body)
	return response.StatusCode, body
}

func decode(t *testing.T, body []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(body, target); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
}

func TestLiveness(t *testing.T) {
	statusCode, body := send(t, http.MethodGet, "/livez")
	if statusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", statusCode, body)
	}
}

func TestHealthReportsUpstreamUp(t *testing.T) {
	statusCode, body := send(t, http.MethodGet, "/health")
	if statusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", statusCode, body)
	}
	var healthBody struct {
		Status       string `json:"status"`
		Dependencies map[string]struct {
			Status string `json:"status"`
		} `json:"dependencies"`
	}
	decode(t, body, &healthBody)
	if healthBody.Status != "up" || healthBody.Dependencies["open_meteo_geocoding"].Status != "up" ||
		healthBody.Dependencies["open_meteo_forecast"].Status != "up" {
		t.Errorf("body = %s, want both Open-Meteo dependencies up", body)
	}
}

func TestUnreachableUpstreamMakesServiceUnhealthyButLive(t *testing.T) {
	unhealthyBaseURL := requiredEnvironment(t, envUnhealthyBaseURL)

	// The first probe runs in the background just after startup.
	deadline := time.Now().Add(requestTimeout)
	statusCode, body := sendTo(t, unhealthyBaseURL, http.MethodGet, "/health")
	for statusCode != http.StatusServiceUnavailable && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		statusCode, body = sendTo(t, unhealthyBaseURL, http.MethodGet, "/health")
	}
	if statusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), `"down"`) {
		t.Errorf("GET /health = %d %s, want 503 with a down dependency", statusCode, body)
	}

	checks := map[string]int{
		"/ready":          http.StatusServiceUnavailable,
		"/livez":          http.StatusOK,
		"/weather/London": http.StatusBadGateway,
	}
	for path, wantStatusCode := range checks {
		statusCode, body := sendTo(t, unhealthyBaseURL, http.MethodGet, path)
		if statusCode != wantStatusCode {
			t.Errorf("GET %s = %d %s, want %d", path, statusCode, body, wantStatusCode)
		}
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
		`upstream_calls_total{endpoint="geocoding",outcome="success",purpose="lookup"}`,
		`upstream_call_duration_seconds_bucket`,
		`upstream_requests_total{purpose="lookup",result="success"`,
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
			name: "invalid UTF-8", method: http.MethodGet, path: "/weather/Lon%FFdon",
			wantStatusCode: http.StatusBadRequest, wantErrorCode: "invalid_location",
		},
		{
			name: "right-to-left override", method: http.MethodGet, path: "/weather/Lon%E2%80%AEdon",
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
	// The failed try is a request sent, and billable, even though the call succeeded.
	failedRequest := `upstream_requests_total{purpose="lookup",result="server_error"`
	if !strings.Contains(string(metrics), failedRequest) {
		t.Error("/metrics does not count the failed request")
	}
}

func TestSpecificationIsServed(t *testing.T) {
	statusCode, body := send(t, http.MethodGet, "/swagger/v1/openapi.yaml")
	if statusCode != http.StatusOK || !strings.Contains(string(body), "openapi: 3.0.3") {
		t.Errorf("GET /swagger/v1/openapi.yaml = %d, want the OpenAPI document", statusCode)
	}
}

func TestDocumentationIsServed(t *testing.T) {
	// The client follows the /swagger redirect, as a browser would.
	statusCode, body := send(t, http.MethodGet, "/swagger")
	if statusCode != http.StatusOK || !strings.Contains(string(body), "swagger-ui") {
		t.Errorf("GET /swagger = %d, want the Swagger UI page", statusCode)
	}
}

// cacheHits reads weather_cache_lookups_total for cacheName's hits from /metrics.
func cacheHits(t *testing.T, cacheName string) float64 {
	t.Helper()
	_, body := send(t, http.MethodGet, "/metrics")
	series := `weather_cache_lookups_total{cache="` + cacheName + `",result="hit"} `
	for _, line := range strings.Split(string(body), "\n") {
		if value, found := strings.CutPrefix(line, series); found {
			hits, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("parse %q: %v", line, err)
			}
			return hits
		}
	}
	return 0
}

func TestRepeatedLookupIsServedFromCache(t *testing.T) {
	send(t, http.MethodGet, "/weather/London")
	geocodingHitsBefore, forecastHitsBefore := cacheHits(t, "geocoding"), cacheHits(t, "forecast")

	statusCode, body := send(t, http.MethodGet, "/weather/london")
	if statusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", statusCode, body)
	}
	if cacheHits(t, "geocoding") <= geocodingHitsBefore ||
		cacheHits(t, "forecast") <= forecastHitsBefore {
		t.Error("a repeated lookup, in different case, was not answered from both caches")
	}
}

func TestUnknownPlaceIsCached(t *testing.T) {
	send(t, http.MethodGet, "/weather/zzqqxxnotaplace")
	hitsBefore := cacheHits(t, "geocoding")

	statusCode, _ := send(t, http.MethodGet, "/weather/zzqqxxnotaplace")
	if statusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", statusCode)
	}
	if cacheHits(t, "geocoding") <= hitsBefore {
		t.Error("a repeated unknown place was not answered from the cache")
	}
}

// loggedLookup is a weather_lookups row.
type loggedLookup struct {
	locationQuery string
	statusCode    int
	traceID       sql.NullString
	responseBody  []byte
}

// waitForLoggedLookup polls MySQL until the lookup with requestID has been written.
func waitForLoggedLookup(t *testing.T, database *sql.DB, requestID string) loggedLookup {
	t.Helper()
	deadline := time.Now().Add(requestTimeout)
	for {
		var row loggedLookup
		err := database.QueryRow(`SELECT location_query, status_code, trace_id, response_body
			FROM weather_lookups WHERE request_id = ?`, requestID).
			Scan(&row.locationQuery, &row.statusCode, &row.traceID, &row.responseBody)
		if err == nil {
			return row
		}
		if !errors.Is(err, sql.ErrNoRows) || time.Now().After(deadline) {
			t.Fatalf("lookup %s was not logged: %v", requestID, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestLookupsAreLoggedToMySQL(t *testing.T) {
	database, err := sql.Open("mysql", requiredEnvironment(t, envMySQLDSN))
	if err != nil {
		t.Fatalf("open MySQL: %v", err)
	}
	defer func() { _ = database.Close() }()

	baseURL := requiredEnvironment(t, envBaseURL)
	runID := strconv.FormatInt(time.Now().UnixNano(), 36)
	// MySQL stores JSON normalized, with its own spacing and key order, so bodies are
	// compared as parsed JSON rather than as bytes.
	type loggedBody struct {
		Location struct {
			Name string `json:"name"`
		} `json:"location"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	testCases := []struct {
		path           string
		wantLocation   string
		wantStatusCode int
		wantBody       func(body loggedBody) bool
	}{
		{"/weather/London", "London", http.StatusOK,
			func(body loggedBody) bool { return body.Location.Name == "London" }},
		{"/weather/zzqqxxnotaplace", "zzqqxxnotaplace", http.StatusNotFound,
			func(body loggedBody) bool { return body.Error.Code == "location_not_found" }},
		// A hostile-looking location is stored as data, and the table keeps working.
		{"/weather/O%27Fallon%3B%20DROP%20TABLE%20weather_lookups",
			"O'Fallon; DROP TABLE weather_lookups", http.StatusNotFound,
			func(body loggedBody) bool { return body.Error.Code == "location_not_found" }},
	}
	for index, testCase := range testCases {
		requestID := "e2e-" + runID + "-" + strconv.Itoa(index)
		sendWithRequestID(t, baseURL, http.MethodGet, testCase.path, requestID)
		row := waitForLoggedLookup(t, database, requestID)

		var body loggedBody
		bodyMatches := json.Unmarshal(row.responseBody, &body) == nil && testCase.wantBody(body)
		if row.locationQuery != testCase.wantLocation || row.statusCode != testCase.wantStatusCode ||
			!row.traceID.Valid || len(row.traceID.String) != 32 || !bodyMatches {
			t.Errorf("%s logged as %q %d trace %v body %s; want %q %d with a trace",
				testCase.path, row.locationQuery, row.statusCode, row.traceID, row.responseBody,
				testCase.wantLocation, testCase.wantStatusCode)
		}
	}

	_, metrics := send(t, http.MethodGet, "/metrics")
	for _, wantMetric := range []string{
		`weather_lookup_log_entries_total{result="written"}`,
		`db_sql_connection_open`,
	} {
		if !strings.Contains(string(metrics), wantMetric) {
			t.Errorf("/metrics does not contain %q", wantMetric)
		}
	}
}

func TestWrongMethodIsRejected(t *testing.T) {
	statusCode, _ := send(t, http.MethodPost, "/weather/London")
	if statusCode != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", statusCode)
	}
}
