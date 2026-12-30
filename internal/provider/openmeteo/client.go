// Package openmeteo implements the weather provider interfaces against the Open-Meteo
// geocoding and forecast APIs (https://open-meteo.com/en/docs).
package openmeteo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// Request parameters and limits.
const (
	// currentVariables are the Open-Meteo "current" fields the client asks for.
	currentVariables = "temperature_2m,relative_humidity_2m,apparent_temperature," +
		"weather_code,wind_speed_10m,wind_direction_10m"
	// maxResponseBytes caps how much of an upstream body is read, so a misbehaving upstream
	// cannot exhaust memory. Real responses are under 2 KiB.
	maxResponseBytes = 1 << 20
	// maxErrorReasonBytes caps how much of an error body is quoted in an error message.
	maxErrorReasonBytes = 512
	// maxPlaceFieldBytes caps each text field of a geocoding result. Real values are far
	// shorter; anything longer is a broken or hostile response, and would not fit the
	// database columns that will store it.
	maxPlaceFieldBytes = 200
	// Valid coordinate ranges, in degrees.
	maxAbsoluteLatitude  = 90
	maxAbsoluteLongitude = 180
)

// Endpoints, as reported to a CallRecorder.
const (
	EndpointGeocoding = "geocoding"
	EndpointForecast  = "forecast"
)

// Call outcomes, as reported to a CallRecorder. They are a fixed set, so a metric labelled
// with them has bounded cardinality whatever the upstream sends.
const (
	OutcomeSuccess  = "success"
	OutcomeNotFound = "not_found"
	// OutcomeTimeout is a call that ran out of time, including every retry.
	OutcomeTimeout = "timeout"
	// OutcomeCanceled is a call abandoned by its caller, which says nothing about the upstream.
	OutcomeCanceled       = "canceled"
	OutcomeTransportError = "transport_error"
	OutcomeRateLimited    = "rate_limited"
	OutcomeServerError    = "server_error"
	OutcomeClientError    = "client_error"
	// OutcomeInvalidResponse is a response that could not be used: an unexpected status, a
	// body that does not decode, or values that fail validation.
	OutcomeInvalidResponse = "invalid_response"
	// OutcomeError is any other failure, such as a request that could not be built.
	OutcomeError = "error"
)

// CallRecorder is told the outcome and duration of every call to an endpoint, after retries.
// It must be safe for concurrent use.
type CallRecorder func(ctx context.Context, endpoint, outcome string, duration time.Duration)

// Client calls the Open-Meteo APIs. It is safe for concurrent use.
type Client struct {
	httpClient   *http.Client
	geocodingURL string
	forecastURL  string
	recordCall   CallRecorder
}

var (
	_ weather.Geocoder          = (*Client)(nil)
	_ weather.ConditionsFetcher = (*Client)(nil)
)

// NewClient returns a Client that sends requests through httpClient and reports every call
// to recordCall, which may be nil. The caller owns the client's timeout and transport, so it
// can share connection pools and instrumentation.
func NewClient(
	httpClient *http.Client, geocodingURL, forecastURL string, recordCall CallRecorder,
) *Client {
	if recordCall == nil {
		recordCall = func(context.Context, string, string, time.Duration) {}
	}
	return &Client{
		httpClient:   httpClient,
		geocodingURL: geocodingURL,
		forecastURL:  forecastURL,
		recordCall:   recordCall,
	}
}

// callError marks an error with the outcome it is reported as. It wraps the error, so the
// weather sentinels it carries still match.
type callError struct {
	outcome string
	err     error
}

func (failure *callError) Error() string { return failure.err.Error() }

func (failure *callError) Unwrap() error { return failure.err }

// failed marks err with outcome.
func failed(outcome string, err error) error {
	return &callError{outcome: outcome, err: err}
}

// record reports a call to endpoint that started at startedAt and returned err.
func (client *Client) record(ctx context.Context, endpoint string, startedAt time.Time, err error) {
	client.recordCall(ctx, endpoint, outcomeOf(err), time.Since(startedAt))
}

// outcomeOf names the outcome of a call that returned err.
func outcomeOf(err error) string {
	var failure *callError
	switch {
	case err == nil:
		return OutcomeSuccess
	case errors.Is(err, weather.ErrLocationNotFound):
		return OutcomeNotFound
	case errors.As(err, &failure):
		return failure.outcome
	default:
		return OutcomeError
	}
}

// geocodingResponse is the subset of the geocoding API response the client reads.
type geocodingResponse struct {
	Results []struct {
		Name      string  `json:"name"`
		Admin1    string  `json:"admin1"`
		Country   string  `json:"country"`
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Timezone  string  `json:"timezone"`
	} `json:"results"`
}

// Geocode resolves name to the best-matching place. Open-Meteo reports "no match" as a
// successful response with no results, which becomes weather.ErrLocationNotFound.
func (client *Client) Geocode(
	ctx context.Context, name string,
) (location weather.Location, err error) {
	defer func(startedAt time.Time) {
		client.record(ctx, EndpointGeocoding, startedAt, err)
	}(time.Now())
	query := url.Values{
		"name":     {name},
		"count":    {"1"},
		"language": {"en"},
		"format":   {"json"},
	}

	var response geocodingResponse
	if err := client.getJSON(ctx, client.geocodingURL, query, &response); err != nil {
		return weather.Location{}, fmt.Errorf("geocoding: %w", err)
	}
	if len(response.Results) == 0 {
		return weather.Location{}, weather.ErrLocationNotFound
	}

	bestMatch := response.Results[0]
	location = weather.Location{
		Name:      bestMatch.Name,
		Region:    bestMatch.Admin1,
		Country:   bestMatch.Country,
		Latitude:  bestMatch.Latitude,
		Longitude: bestMatch.Longitude,
		Timezone:  bestMatch.Timezone,
	}
	if err := validateLocation(location); err != nil {
		return weather.Location{}, failed(OutcomeInvalidResponse,
			fmt.Errorf("geocoding: %w: %w", weather.ErrUpstreamUnavailable, err))
	}
	return location, nil
}

// validateLocation rejects a geocoding result the service should not pass on to clients or
// storage: a missing name, implausibly long text, or coordinates outside the globe. Text is
// always valid UTF-8, because encoding/json replaces invalid bytes with U+FFFD.
func validateLocation(location weather.Location) error {
	if location.Name == "" {
		return errors.New("result has no name")
	}
	textFields := map[string]string{
		"name":     location.Name,
		"region":   location.Region,
		"country":  location.Country,
		"timezone": location.Timezone,
	}
	for fieldName, value := range textFields {
		if len(value) > maxPlaceFieldBytes {
			return fmt.Errorf("result %s is longer than %d bytes", fieldName, maxPlaceFieldBytes)
		}
	}
	if location.Latitude < -maxAbsoluteLatitude || location.Latitude > maxAbsoluteLatitude ||
		location.Longitude < -maxAbsoluteLongitude || location.Longitude > maxAbsoluteLongitude {
		return fmt.Errorf("result coordinates (%v, %v) are out of range",
			location.Latitude, location.Longitude)
	}
	return nil
}

// forecastResponse is the subset of the forecast API response the client reads. Current is a
// pointer so a response without the block is detected rather than read as all zeros.
type forecastResponse struct {
	Current *struct {
		// Time is Unix seconds because the request sets timeformat=unixtime.
		Time                int64   `json:"time"`
		Temperature         float64 `json:"temperature_2m"`
		RelativeHumidity    float64 `json:"relative_humidity_2m"`
		ApparentTemperature float64 `json:"apparent_temperature"`
		WeatherCode         int     `json:"weather_code"`
		WindSpeed           float64 `json:"wind_speed_10m"`
		WindDirection       float64 `json:"wind_direction_10m"`
	} `json:"current"`
}

// CurrentConditions returns the latest observation at the coordinate. Units are the API
// defaults: degrees Celsius, percent, km/h, and degrees.
func (client *Client) CurrentConditions(
	ctx context.Context, latitude, longitude float64,
) (conditions weather.Conditions, err error) {
	defer func(startedAt time.Time) {
		client.record(ctx, EndpointForecast, startedAt, err)
	}(time.Now())
	query := url.Values{
		"latitude":   {strconv.FormatFloat(latitude, 'f', -1, 64)},
		"longitude":  {strconv.FormatFloat(longitude, 'f', -1, 64)},
		"current":    {currentVariables},
		"timeformat": {"unixtime"},
	}

	var response forecastResponse
	if err := client.getJSON(ctx, client.forecastURL, query, &response); err != nil {
		return weather.Conditions{}, fmt.Errorf("forecast: %w", err)
	}
	if response.Current == nil {
		return weather.Conditions{}, failed(OutcomeInvalidResponse, fmt.Errorf(
			"forecast: %w: response has no current block", weather.ErrUpstreamUnavailable))
	}

	current := response.Current
	return weather.Conditions{
		ObservedAt:                 time.Unix(current.Time, 0).UTC(),
		TemperatureCelsius:         current.Temperature,
		ApparentTemperatureCelsius: current.ApparentTemperature,
		RelativeHumidityPercent:    current.RelativeHumidity,
		WindSpeedKilometersPerHour: current.WindSpeed,
		WindDirectionDegrees:       current.WindDirection,
		WeatherCode:                current.WeatherCode,
	}, nil
}

// Probe locations for health checks: a place that always exists, and coordinates that are
// always valid.
const (
	probePlaceName = "London"
	probeLatitude  = "0"
	probeLongitude = "0"
)

// CheckGeocoding returns nil when the geocoding API answers a known query successfully.
func (client *Client) CheckGeocoding(ctx context.Context) (err error) {
	defer func(startedAt time.Time) {
		client.record(ctx, EndpointGeocoding, startedAt, err)
	}(time.Now())
	var response geocodingResponse
	query := url.Values{"name": {probePlaceName}, "count": {"1"}}
	if err := client.getJSON(ctx, client.geocodingURL, query, &response); err != nil {
		return fmt.Errorf("geocoding: %w", err)
	}
	return nil
}

// CheckForecast returns nil when the forecast API answers a minimal query successfully.
func (client *Client) CheckForecast(ctx context.Context) (err error) {
	defer func(startedAt time.Time) {
		client.record(ctx, EndpointForecast, startedAt, err)
	}(time.Now())
	var response forecastResponse
	// Same time format as CurrentConditions, because the response decodes into the same type.
	query := url.Values{
		"latitude":   {probeLatitude},
		"longitude":  {probeLongitude},
		"current":    {"temperature_2m"},
		"timeformat": {"unixtime"},
	}
	if err := client.getJSON(ctx, client.forecastURL, query, &response); err != nil {
		return fmt.Errorf("forecast: %w", err)
	}
	return nil
}

// getJSON sends a GET to endpointURL with query and decodes a 2xx JSON body into target.
// Every failure wraps weather.ErrUpstreamTimeout or weather.ErrUpstreamUnavailable, and is
// marked with its outcome.
func (client *Client) getJSON(
	ctx context.Context, endpointURL string, query url.Values, target any,
) error {
	requestURL, err := withQuery(endpointURL, query)
	if err != nil {
		return failed(OutcomeError,
			fmt.Errorf("%w: build request: %w", weather.ErrUpstreamUnavailable, err))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, http.NoBody)
	if err != nil {
		return failed(OutcomeError,
			fmt.Errorf("%w: build request: %w", weather.ErrUpstreamUnavailable, err))
	}
	request.Header.Set("Accept", "application/json")

	response, err := client.httpClient.Do(request)
	if err != nil {
		return classifyTransportError(err)
	}
	defer func() { _ = response.Body.Close() }()

	limitedBody := io.LimitReader(response.Body, maxResponseBytes)
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return failed(statusOutcome(response.StatusCode), fmt.Errorf("%w: status %d: %s",
			weather.ErrUpstreamUnavailable, response.StatusCode, errorReason(limitedBody)))
	}

	if err := json.NewDecoder(limitedBody).Decode(target); err != nil {
		return failed(OutcomeInvalidResponse,
			fmt.Errorf("%w: decode response: %w", weather.ErrUpstreamUnavailable, err))
	}
	return nil
}

// withQuery adds query to endpointURL, keeping any parameters the endpoint already has, such
// as an API key in the configured URL.
func withQuery(endpointURL string, query url.Values) (string, error) {
	parsedURL, err := url.Parse(endpointURL)
	if err != nil {
		return "", err
	}
	mergedQuery := parsedURL.Query()
	for key, values := range query {
		mergedQuery[key] = values
	}
	parsedURL.RawQuery = mergedQuery.Encode()
	return parsedURL.String(), nil
}

// statusOutcome names the outcome of a call answered with a status other than 2xx.
func statusOutcome(statusCode int) string {
	switch {
	case statusCode == http.StatusTooManyRequests:
		return OutcomeRateLimited
	case statusCode >= http.StatusInternalServerError:
		return OutcomeServerError
	case statusCode >= http.StatusBadRequest:
		return OutcomeClientError
	default:
		// 1xx and 3xx: the client follows no redirects, and the API sends none.
		return OutcomeInvalidResponse
	}
}

// classifyTransportError separates timeouts, which callers report as 504, from every other
// transport failure. Both the client's own timeout and an expired request context count. A
// cancelled call is reported separately, because the caller ended it, not the upstream.
func classifyTransportError(err error) error {
	var networkError net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return failed(OutcomeCanceled, fmt.Errorf("%w: %w", weather.ErrUpstreamUnavailable, err))
	case errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &networkError) && networkError.Timeout()):
		return failed(OutcomeTimeout, fmt.Errorf("%w: %w", weather.ErrUpstreamTimeout, err))
	default:
		return failed(OutcomeTransportError,
			fmt.Errorf("%w: %w", weather.ErrUpstreamUnavailable, err))
	}
}

// errorReason extracts Open-Meteo's {"error": true, "reason": "..."} message from an error
// body, or quotes the start of the body when it is not in that shape.
func errorReason(body io.Reader) string {
	rawBody, _ := io.ReadAll(io.LimitReader(body, maxErrorReasonBytes))

	var structuredError struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(rawBody, &structuredError) == nil && structuredError.Reason != "" {
		return structuredError.Reason
	}
	return strings.TrimSpace(string(rawBody))
}
