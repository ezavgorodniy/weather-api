package openmeteo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// Canned bodies copied from real Open-Meteo responses, trimmed to the fields the client reads.
const (
	londonGeocodingBody = `{"results":[{"name":"London","latitude":51.50853,` +
		`"longitude":-0.12574,"country":"United Kingdom","admin1":"England",` +
		`"timezone":"Europe/London"}]}`
	noResultsGeocodingBody = `{"generationtime_ms":0.05}`
	londonForecastBody     = `{"current":{"time":1798583400,"temperature_2m":11.0,` +
		`"relative_humidity_2m":77,"apparent_temperature":7.3,"weather_code":3,` +
		`"wind_speed_10m":20.5,"wind_direction_10m":228}}`
)

// cannedUpstream serves body with statusCode and records the last request it received.
type cannedUpstream struct {
	statusCode    int
	body          string
	lastRequest   *http.Request
	server        *httptest.Server
	responseDelay time.Duration
}

func newCannedUpstream(t *testing.T, statusCode int, body string) *cannedUpstream {
	t.Helper()
	upstream := &cannedUpstream{statusCode: statusCode, body: body}
	upstream.server = httptest.NewServer(http.HandlerFunc(
		func(responseWriter http.ResponseWriter, request *http.Request) {
			upstream.lastRequest = request
			if upstream.responseDelay > 0 {
				time.Sleep(upstream.responseDelay)
			}
			responseWriter.WriteHeader(upstream.statusCode)
			_, _ = responseWriter.Write([]byte(upstream.body))
		}))
	t.Cleanup(upstream.server.Close)
	return upstream
}

func (upstream *cannedUpstream) client() *Client {
	return NewClient(upstream.server.Client(), upstream.server.URL, upstream.server.URL, nil)
}

func TestGeocodeReturnsBestMatch(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, londonGeocodingBody)

	location, err := upstream.client().Geocode(context.Background(), "London")
	if err != nil {
		t.Fatalf("Geocode() error = %v, want nil", err)
	}

	want := weather.Location{
		Name:      "London",
		Region:    "England",
		Country:   "United Kingdom",
		Latitude:  51.50853,
		Longitude: -0.12574,
		Timezone:  "Europe/London",
	}
	if location != want {
		t.Errorf("Geocode() = %+v, want %+v", location, want)
	}

	query := upstream.lastRequest.URL.Query()
	if query.Get("name") != "London" || query.Get("count") != "1" {
		t.Errorf("query = %v, want name=London and count=1", query)
	}
	if accept := upstream.lastRequest.Header.Get("Accept"); accept != "application/json" {
		t.Errorf("Accept = %q, want application/json", accept)
	}
}

func TestGeocodeReportsNoResultsAsNotFound(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, noResultsGeocodingBody)

	_, err := upstream.client().Geocode(context.Background(), "Atlantis")
	if !errors.Is(err, weather.ErrLocationNotFound) {
		t.Errorf("Geocode() error = %v, want ErrLocationNotFound", err)
	}
}

func TestGeocodeReportsUpstreamFailure(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusInternalServerError, "boom")

	_, err := upstream.client().Geocode(context.Background(), "London")
	if !errors.Is(err, weather.ErrUpstreamUnavailable) {
		t.Errorf("Geocode() error = %v, want ErrUpstreamUnavailable", err)
	}
	if !strings.HasPrefix(err.Error(), "geocoding:") {
		t.Errorf("error %q does not say which upstream call failed", err)
	}
}

func TestCurrentConditionsReturnsObservation(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, londonForecastBody)

	conditions, err := upstream.client().CurrentConditions(context.Background(), 51.5, -0.125)
	if err != nil {
		t.Fatalf("CurrentConditions() error = %v, want nil", err)
	}

	want := weather.Conditions{
		ObservedAt:                 time.Unix(1798583400, 0).UTC(),
		TemperatureCelsius:         11.0,
		ApparentTemperatureCelsius: 7.3,
		RelativeHumidityPercent:    77,
		WindSpeedKilometersPerHour: 20.5,
		WindDirectionDegrees:       228,
		WeatherCode:                3,
	}
	if conditions != want {
		t.Errorf("CurrentConditions() = %+v, want %+v", conditions, want)
	}

	query := upstream.lastRequest.URL.Query()
	wantQuery := url.Values{
		"latitude":   {"51.5"},
		"longitude":  {"-0.125"},
		"current":    {currentVariables},
		"timeformat": {"unixtime"},
	}
	if query.Encode() != wantQuery.Encode() {
		t.Errorf("query = %s, want %s", query.Encode(), wantQuery.Encode())
	}
}

func TestCurrentConditionsRejectsResponseWithoutCurrentBlock(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, `{"latitude":51.5}`)

	_, err := upstream.client().CurrentConditions(context.Background(), 51.5, -0.125)
	if !errors.Is(err, weather.ErrUpstreamUnavailable) {
		t.Errorf("CurrentConditions() error = %v, want ErrUpstreamUnavailable", err)
	}
}

func TestCurrentConditionsReportsUpstreamFailure(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusServiceUnavailable, "")

	_, err := upstream.client().CurrentConditions(context.Background(), 51.5, -0.125)
	if !errors.Is(err, weather.ErrUpstreamUnavailable) {
		t.Errorf("CurrentConditions() error = %v, want ErrUpstreamUnavailable", err)
	}
	if !strings.HasPrefix(err.Error(), "forecast:") {
		t.Errorf("error %q does not say which upstream call failed", err)
	}
}

func TestErrorStatusIncludesUpstreamReason(t *testing.T) {
	testCases := []struct {
		name       string
		body       string
		wantReason string
	}{
		{
			name:       "structured reason",
			body:       `{"error":true,"reason":"Latitude must be in range of -90 to 90°."}`,
			wantReason: "Latitude must be in range of -90 to 90°.",
		},
		{name: "plain text", body: "  bad gateway \n", wantReason: "status 400: bad gateway"},
		{name: "json without reason", body: `{"error":true}`, wantReason: `{"error":true}`},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			upstream := newCannedUpstream(t, http.StatusBadRequest, testCase.body)
			_, err := upstream.client().CurrentConditions(context.Background(), 999, 0)
			if err == nil || !strings.Contains(err.Error(), testCase.wantReason) {
				t.Errorf("error = %v, want it to contain %q", err, testCase.wantReason)
			}
		})
	}
}

func TestInvalidJSONIsUpstreamUnavailable(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, "<html>not json</html>")

	_, err := upstream.client().Geocode(context.Background(), "London")
	if !errors.Is(err, weather.ErrUpstreamUnavailable) || !strings.Contains(err.Error(), "decode") {
		t.Errorf("Geocode() error = %v, want a decode ErrUpstreamUnavailable", err)
	}
}

func TestStatusBelow200IsUpstreamUnavailable(t *testing.T) {
	// A server cannot send a final 1xx, so a fake transport supplies one.
	informationalTransport := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusContinue,
			Body:       http.NoBody,
		}, nil
	})
	client := NewClient(&http.Client{Transport: informationalTransport}, "http://x", "http://x", nil)

	_, err := client.Geocode(context.Background(), "London")
	if !errors.Is(err, weather.ErrUpstreamUnavailable) {
		t.Errorf("Geocode() error = %v, want ErrUpstreamUnavailable", err)
	}
}

func TestClientTimeoutIsUpstreamTimeout(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, londonGeocodingBody)
	upstream.responseDelay = 200 * time.Millisecond

	httpClient := upstream.server.Client()
	httpClient.Timeout = 20 * time.Millisecond
	client := NewClient(httpClient, upstream.server.URL, upstream.server.URL, nil)

	_, err := client.Geocode(context.Background(), "London")
	if !errors.Is(err, weather.ErrUpstreamTimeout) {
		t.Errorf("Geocode() error = %v, want ErrUpstreamTimeout", err)
	}
}

func TestExpiredContextIsUpstreamTimeout(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, londonGeocodingBody)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, err := upstream.client().Geocode(ctx, "London")
	if !errors.Is(err, weather.ErrUpstreamTimeout) {
		t.Errorf("Geocode() error = %v, want ErrUpstreamTimeout", err)
	}
}

func TestConnectionFailureIsUpstreamUnavailable(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, londonGeocodingBody)
	unreachableURL := upstream.server.URL
	upstream.server.Close()

	client := NewClient(&http.Client{}, unreachableURL, unreachableURL, nil)
	_, err := client.Geocode(context.Background(), "London")
	if !errors.Is(err, weather.ErrUpstreamUnavailable) {
		t.Errorf("Geocode() error = %v, want ErrUpstreamUnavailable", err)
	}
	if errors.Is(err, weather.ErrUpstreamTimeout) {
		t.Errorf("Geocode() error = %v, a refused connection is not a timeout", err)
	}
}

func TestInvalidEndpointURLIsUpstreamUnavailable(t *testing.T) {
	client := NewClient(&http.Client{}, "://not-a-url", "://not-a-url", nil)

	_, err := client.Geocode(context.Background(), "London")
	if !errors.Is(err, weather.ErrUpstreamUnavailable) || !strings.Contains(err.Error(), "build") {
		t.Errorf("Geocode() error = %v, want a build-request ErrUpstreamUnavailable", err)
	}
}

// roundTripperFunc adapts a function to http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (roundTrip roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestHealthChecks(t *testing.T) {
	healthy := newCannedUpstream(t, http.StatusOK, `{}`)
	unhealthy := newCannedUpstream(t, http.StatusServiceUnavailable, "down")

	if err := healthy.client().CheckGeocoding(context.Background()); err != nil {
		t.Errorf("CheckGeocoding() healthy error = %v, want nil", err)
	}
	if healthy.lastRequest.URL.Query().Get("name") != probePlaceName {
		t.Errorf("geocoding probe query = %v, want name=%s",
			healthy.lastRequest.URL.Query(), probePlaceName)
	}
	if err := healthy.client().CheckForecast(context.Background()); err != nil {
		t.Errorf("CheckForecast() healthy error = %v, want nil", err)
	}
	// Without unixtime the real API sends an ISO time string that the response type rejects.
	if healthy.lastRequest.URL.Query().Get("timeformat") != "unixtime" {
		t.Errorf("forecast probe query = %v, want timeformat=unixtime",
			healthy.lastRequest.URL.Query())
	}

	if err := unhealthy.client().CheckGeocoding(context.Background()); err == nil ||
		!strings.HasPrefix(err.Error(), "geocoding:") {
		t.Errorf("CheckGeocoding() unhealthy error = %v, want a geocoding error", err)
	}
	if err := unhealthy.client().CheckForecast(context.Background()); err == nil ||
		!strings.HasPrefix(err.Error(), "forecast:") {
		t.Errorf("CheckForecast() unhealthy error = %v, want a forecast error", err)
	}
}

func TestGeocodeRejectsImplausibleResults(t *testing.T) {
	testCases := map[string]string{
		"no name":             `{"results":[{"name":"","latitude":1,"longitude":1}]}`,
		"latitude too large":  `{"results":[{"name":"X","latitude":91,"longitude":1}]}`,
		"longitude too small": `{"results":[{"name":"X","latitude":1,"longitude":-181}]}`,
		"overlong country": `{"results":[{"name":"X","latitude":1,"longitude":1,"country":"` +
			strings.Repeat("a", maxPlaceFieldBytes+1) + `"}]}`,
	}
	for name, body := range testCases {
		t.Run(name, func(t *testing.T) {
			upstream := newCannedUpstream(t, http.StatusOK, body)
			_, err := upstream.client().Geocode(context.Background(), "X")
			if !errors.Is(err, weather.ErrUpstreamUnavailable) {
				t.Errorf("Geocode() error = %v, want ErrUpstreamUnavailable", err)
			}
		})
	}
}

func TestGeocodeNeverReturnsInvalidUTF8(t *testing.T) {
	// validateLocation relies on encoding/json replacing invalid bytes with U+FFFD.
	upstream := newCannedUpstream(t, http.StatusOK,
		"{\"results\":[{\"name\":\"Lon\xffdon\",\"latitude\":1,\"longitude\":1}]}")
	location, err := upstream.client().Geocode(context.Background(), "London")
	if err != nil || !utf8.ValidString(location.Name) {
		t.Errorf("Geocode() = %q, %v; want valid UTF-8", location.Name, err)
	}
}

func TestGeocodeAcceptsBoundaryCoordinates(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK,
		`{"results":[{"name":"Pole","latitude":-90,"longitude":180}]}`)
	if _, err := upstream.client().Geocode(context.Background(), "Pole"); err != nil {
		t.Errorf("Geocode() error = %v, want boundary coordinates accepted", err)
	}
}

func TestConfiguredQueryParametersAreKept(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, londonGeocodingBody)
	client := NewClient(upstream.server.Client(), upstream.server.URL+"/v1/search?apikey=secret",
		upstream.server.URL, nil)

	if _, err := client.Geocode(context.Background(), "London"); err != nil {
		t.Fatalf("Geocode() error = %v", err)
	}
	query := upstream.lastRequest.URL.Query()
	if query.Get("apikey") != "secret" || query.Get("name") != "London" ||
		upstream.lastRequest.URL.Path != "/v1/search" {
		t.Errorf("request = %s, want the configured apikey kept beside the lookup parameters",
			upstream.lastRequest.URL)
	}
}

func TestUnbuildableRequestIsUpstreamUnavailable(t *testing.T) {
	upstream := newCannedUpstream(t, http.StatusOK, londonGeocodingBody)
	// A nil context is the one way a parsed URL still fails to become a request.
	//nolint:staticcheck // SA1012: the nil context is the point of the test.
	_, err := upstream.client().Geocode(nil, "London")
	if !errors.Is(err, weather.ErrUpstreamUnavailable) || !strings.Contains(err.Error(), "build") {
		t.Errorf("Geocode() error = %v, want a build-request ErrUpstreamUnavailable", err)
	}
}

// recordedCall is one call reported to a CallRecorder.
type recordedCall struct {
	endpoint string
	outcome  string
}

// callLog collects the calls a client reports.
type callLog struct {
	calls []recordedCall
}

func (log *callLog) record(_ context.Context, endpoint, outcome string, duration time.Duration) {
	if duration < 0 {
		panic("negative call duration")
	}
	log.calls = append(log.calls, recordedCall{endpoint: endpoint, outcome: outcome})
}

func TestEveryCallReportsItsOutcome(t *testing.T) {
	implausibleBody := `{"results":[{"name":"X","latitude":91,"longitude":0}]}`
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()

	testCases := []struct {
		name         string
		statusCode   int
		body         string
		ctx          context.Context
		call         func(ctx context.Context, client *Client) error
		wantEndpoint string
		wantOutcome  string
	}{
		{"geocoding success", http.StatusOK, londonGeocodingBody, nil, geocode,
			EndpointGeocoding, OutcomeSuccess},
		{"forecast success", http.StatusOK, londonForecastBody, nil, forecast,
			EndpointForecast, OutcomeSuccess},
		{"no such place", http.StatusOK, noResultsGeocodingBody, nil, geocode,
			EndpointGeocoding, OutcomeNotFound},
		{"rate limited", http.StatusTooManyRequests, `{}`, nil, forecast,
			EndpointForecast, OutcomeRateLimited},
		{"server error", http.StatusServiceUnavailable, `{}`, nil, geocode,
			EndpointGeocoding, OutcomeServerError},
		{"client error", http.StatusBadRequest, `{"error":true}`, nil, forecast,
			EndpointForecast, OutcomeClientError},
		{"redirect", http.StatusFound, ``, nil, geocode,
			EndpointGeocoding, OutcomeInvalidResponse},
		{"undecodable body", http.StatusOK, `not json`, nil, forecast,
			EndpointForecast, OutcomeInvalidResponse},
		{"no current block", http.StatusOK, `{}`, nil, forecast,
			EndpointForecast, OutcomeInvalidResponse},
		{"implausible place", http.StatusOK, implausibleBody, nil, geocode,
			EndpointGeocoding, OutcomeInvalidResponse},
		{"expired context", http.StatusOK, londonGeocodingBody, expired, geocode,
			EndpointGeocoding, OutcomeTimeout},
		{"cancelled by the caller", http.StatusOK, londonGeocodingBody, canceled, geocode,
			EndpointGeocoding, OutcomeCanceled},
		{"geocoding probe", http.StatusOK, londonGeocodingBody, nil,
			func(ctx context.Context, client *Client) error { return client.CheckGeocoding(ctx) },
			EndpointGeocoding, OutcomeSuccess},
		{"forecast probe", http.StatusServiceUnavailable, `{}`, nil,
			func(ctx context.Context, client *Client) error { return client.CheckForecast(ctx) },
			EndpointForecast, OutcomeServerError},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			upstream := newCannedUpstream(t, testCase.statusCode, testCase.body)
			log := &callLog{}
			client := NewClient(upstream.server.Client(), upstream.server.URL,
				upstream.server.URL, log.record)
			ctx := testCase.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			_ = testCase.call(ctx, client)

			want := []recordedCall{{endpoint: testCase.wantEndpoint, outcome: testCase.wantOutcome}}
			if len(log.calls) != 1 || log.calls[0] != want[0] {
				t.Errorf("recorded %v, want %v", log.calls, want)
			}
		})
	}
}

func TestCallOutcomesForFailuresBeforeAResponse(t *testing.T) {
	unreachable := (&url.URL{Scheme: "http", Host: "127.0.0.1:1"}).String()
	testCases := map[string]struct {
		client      *Client
		wantOutcome string
	}{
		"connection refused": {
			NewClient(&http.Client{}, unreachable, unreachable, nil), OutcomeTransportError,
		},
		"unbuildable request": {
			NewClient(&http.Client{}, "://not-a-url", "://not-a-url", nil), OutcomeError,
		},
	}
	for name, testCase := range testCases {
		t.Run(name, func(t *testing.T) {
			log := &callLog{}
			testCase.client.recordCall = log.record
			_, _ = testCase.client.Geocode(context.Background(), "London")
			if len(log.calls) != 1 || log.calls[0].outcome != testCase.wantOutcome {
				t.Errorf("recorded %v, want one %s call", log.calls, testCase.wantOutcome)
			}
		})
	}
	if outcome := outcomeOf(errors.New("unmarked")); outcome != OutcomeError {
		t.Errorf("outcomeOf(unmarked) = %q, want %q", outcome, OutcomeError)
	}
}

func geocode(ctx context.Context, client *Client) error {
	_, err := client.Geocode(ctx, "London")
	return err
}

func forecast(ctx context.Context, client *Client) error {
	_, err := client.CurrentConditions(ctx, 51.5, -0.12)
	return err
}
