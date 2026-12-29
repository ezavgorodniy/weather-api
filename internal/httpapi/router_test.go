package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// fakeWeatherLooker returns a canned report or error and records the location it received.
type fakeWeatherLooker struct {
	report           weather.Report
	err              error
	receivedLocation string
}

func (looker *fakeWeatherLooker) Lookup(
	_ context.Context, location string,
) (weather.Report, error) {
	looker.receivedLocation = location
	return looker.report, looker.err
}

var _ WeatherLooker = (*fakeWeatherLooker)(nil)

// fakeHealth returns a canned report.
type fakeHealth struct {
	report health.Report
}

func (fake *fakeHealth) Report() health.Report {
	return fake.report
}

func healthyReport() health.Report {
	return health.Report{Status: health.StatusUp, Dependencies: map[string]health.DependencyResult{
		"upstream": {Status: health.StatusUp},
	}}
}

// testRouter builds a router with looker and inert defaults for the other dependencies.
func testRouter(looker WeatherLooker) http.Handler {
	return NewRouter(Dependencies{
		WeatherLooker: looker,
		Readiness:     &Readiness{},
		Health:        &fakeHealth{report: healthyReport()},
		MetricsHandler: http.HandlerFunc(func(responseWriter http.ResponseWriter, _ *http.Request) {
			_, _ = responseWriter.Write([]byte("fake_metric 1\n"))
		}),
	})
}

func serve(handler http.Handler, method, target string) *httptest.ResponseRecorder {
	responseRecorder := httptest.NewRecorder()
	handler.ServeHTTP(responseRecorder, httptest.NewRequest(method, target, nil))
	return responseRecorder
}

func TestLivenessReturnsOK(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/livez")

	if responseRecorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", responseRecorder.Code, http.StatusOK)
	}
	contentType := responseRecorder.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
	var statusResponse StatusResponse
	if err := json.NewDecoder(responseRecorder.Body).Decode(&statusResponse); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if statusResponse.Status != statusOK {
		t.Errorf("status field = %q, want %q", statusResponse.Status, statusOK)
	}
}

func TestLivenessRejectsWrongMethod(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodPost, "/livez")

	if responseRecorder.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want %d", responseRecorder.Code, http.StatusMethodNotAllowed)
	}
}

func TestHealthReportsDependencies(t *testing.T) {
	checkedAt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	testCases := []struct {
		name           string
		report         health.Report
		wantStatusCode int
	}{
		{
			name: "up",
			report: health.Report{Status: health.StatusUp,
				Dependencies: map[string]health.DependencyResult{
					"open_meteo_forecast": {Status: health.StatusUp, CheckedAt: checkedAt},
				}},
			wantStatusCode: http.StatusOK,
		},
		{
			name: "down",
			report: health.Report{Status: health.StatusDown,
				Dependencies: map[string]health.DependencyResult{
					"open_meteo_forecast": {
						Status: health.StatusDown, Error: "status 503", CheckedAt: checkedAt,
					},
				}},
			wantStatusCode: http.StatusServiceUnavailable,
		},
		{
			name: "unknown",
			report: health.Report{Status: health.StatusUnknown,
				Dependencies: map[string]health.DependencyResult{
					"open_meteo_forecast": {Status: health.StatusUnknown},
				}},
			wantStatusCode: http.StatusServiceUnavailable,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			router := NewRouter(Dependencies{
				Readiness:      &Readiness{},
				Health:         &fakeHealth{report: testCase.report},
				MetricsHandler: http.NotFoundHandler(),
			})
			responseRecorder := serve(router, http.MethodGet, "/health")
			if responseRecorder.Code != testCase.wantStatusCode {
				t.Errorf("status = %d, want %d", responseRecorder.Code, testCase.wantStatusCode)
			}

			var healthResponse HealthResponse
			if err := json.NewDecoder(responseRecorder.Body).Decode(&healthResponse); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			want := testCase.report.Dependencies["open_meteo_forecast"]
			got := healthResponse.Dependencies["open_meteo_forecast"]
			if healthResponse.Status != testCase.report.Status || got.Status != want.Status ||
				got.Error != want.Error {
				t.Errorf("body = %+v, want it to mirror %+v", healthResponse, testCase.report)
			}
			if want.CheckedAt.IsZero() != (got.CheckedAt == nil) {
				t.Errorf("checked_at = %v, want present only after a probe", got.CheckedAt)
			}
		})
	}
}

func TestReadyCombinesDrainingAndDependencies(t *testing.T) {
	testCases := []struct {
		name           string
		draining       bool
		healthStatus   health.Status
		wantStatusCode int
		wantStatus     string
	}{
		{"ready", false, health.StatusUp, http.StatusOK, statusOK},
		{"draining", true, health.StatusUp, http.StatusServiceUnavailable, statusDraining},
		{"dependency down", false, health.StatusDown, http.StatusServiceUnavailable,
			statusDependenciesUnavailable},
		{"dependency unknown", false, health.StatusUnknown, http.StatusServiceUnavailable,
			statusDependenciesUnavailable},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			readiness := &Readiness{}
			if testCase.draining {
				readiness.StartDraining()
			}
			router := NewRouter(Dependencies{
				Readiness:      readiness,
				Health:         &fakeHealth{report: health.Report{Status: testCase.healthStatus}},
				MetricsHandler: http.NotFoundHandler(),
			})

			responseRecorder := serve(router, http.MethodGet, "/ready")
			var statusResponse StatusResponse
			if err := json.NewDecoder(responseRecorder.Body).Decode(&statusResponse); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if responseRecorder.Code != testCase.wantStatusCode ||
				statusResponse.Status != testCase.wantStatus {
				t.Errorf("GET /ready = %d %q, want %d %q", responseRecorder.Code,
					statusResponse.Status, testCase.wantStatusCode, testCase.wantStatus)
			}
		})
	}
}

func TestUnknownRouteReturnsNotFound(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/nope")

	if responseRecorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", responseRecorder.Code, http.StatusNotFound)
	}
}

func TestWeatherReturnsReport(t *testing.T) {
	observedAt := time.Date(2026, 12, 29, 22, 30, 0, 0, time.UTC)
	looker := &fakeWeatherLooker{report: weather.Report{
		Location: weather.Location{
			Name: "São Paulo", Region: "São Paulo", Country: "Brazil",
			Latitude: -23.5, Longitude: -46.6, Timezone: "America/Sao_Paulo",
		},
		Current: weather.Conditions{
			ObservedAt:                 observedAt,
			TemperatureCelsius:         25.5,
			ApparentTemperatureCelsius: 27,
			RelativeHumidityPercent:    80,
			WindSpeedKilometersPerHour: 10,
			WindDirectionDegrees:       90,
			WeatherCode:                2,
			Description:                "Partly cloudy",
		},
	}}

	responseRecorder := serve(testRouter(looker), http.MethodGet, "/weather/S%C3%A3o%20Paulo")

	if responseRecorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s",
			responseRecorder.Code, http.StatusOK, responseRecorder.Body)
	}
	if looker.receivedLocation != "São Paulo" {
		t.Errorf("looker received %q, want the decoded path value %q",
			looker.receivedLocation, "São Paulo")
	}

	var weatherResponse WeatherResponse
	if err := json.NewDecoder(responseRecorder.Body).Decode(&weatherResponse); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	want := newWeatherResponse(looker.report)
	if weatherResponse != want {
		t.Errorf("body = %+v, want %+v", weatherResponse, want)
	}
	if weatherResponse.Location.Name != "São Paulo" || weatherResponse.Current.WeatherCode != 2 {
		t.Errorf("body did not round-trip the report: %+v", weatherResponse)
	}
}

func TestWeatherMapsErrorsToStatusCodes(t *testing.T) {
	testCases := []struct {
		name           string
		lookupError    error
		wantStatusCode int
		wantErrorCode  string
	}{
		{
			name:           "invalid location",
			lookupError:    fmt.Errorf("%w: must not be empty", weather.ErrInvalidLocation),
			wantStatusCode: http.StatusBadRequest,
			wantErrorCode:  ErrorCodeInvalidLocation,
		},
		{
			name:           "not found",
			lookupError:    fmt.Errorf("geocode: %w", weather.ErrLocationNotFound),
			wantStatusCode: http.StatusNotFound,
			wantErrorCode:  ErrorCodeLocationNotFound,
		},
		{
			name:           "upstream timeout",
			lookupError:    fmt.Errorf("forecast: %w", weather.ErrUpstreamTimeout),
			wantStatusCode: http.StatusGatewayTimeout,
			wantErrorCode:  ErrorCodeUpstreamTimeout,
		},
		{
			name:           "upstream unavailable",
			lookupError:    fmt.Errorf("forecast: %w: status 500", weather.ErrUpstreamUnavailable),
			wantStatusCode: http.StatusBadGateway,
			wantErrorCode:  ErrorCodeUpstreamUnavailable,
		},
		{
			name:           "unexpected",
			lookupError:    errors.New("something else"),
			wantStatusCode: http.StatusInternalServerError,
			wantErrorCode:  ErrorCodeInternal,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			looker := &fakeWeatherLooker{err: testCase.lookupError}
			responseRecorder := serve(testRouter(looker), http.MethodGet, "/weather/anywhere")

			if responseRecorder.Code != testCase.wantStatusCode {
				t.Errorf("status = %d, want %d", responseRecorder.Code, testCase.wantStatusCode)
			}
			var errorResponse ErrorResponse
			if err := json.NewDecoder(responseRecorder.Body).Decode(&errorResponse); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if errorResponse.Error.Code != testCase.wantErrorCode {
				t.Errorf("error code = %q, want %q", errorResponse.Error.Code, testCase.wantErrorCode)
			}
			if errorResponse.Error.Message == "" {
				t.Error("error message is empty")
			}
		})
	}
}

func TestWeatherWithoutLocationIsNotFound(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/weather/")

	if responseRecorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", responseRecorder.Code, http.StatusNotFound)
	}
}

func TestMetricsDelegatesToMetricsHandler(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/metrics")

	if responseRecorder.Code != http.StatusOK || responseRecorder.Body.String() != "fake_metric 1\n" {
		t.Errorf("GET /metrics = %d %q, want the metrics handler's output",
			responseRecorder.Code, responseRecorder.Body.String())
	}
}
