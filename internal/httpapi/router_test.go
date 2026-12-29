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

// testRouter builds a router with looker and inert defaults for the other dependencies.
func testRouter(looker WeatherLooker) http.Handler {
	return NewRouter(Dependencies{
		WeatherLooker: looker,
		Readiness:     &Readiness{},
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

func TestHealthReturnsOK(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/health")

	if responseRecorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", responseRecorder.Code, http.StatusOK)
	}
	contentType := responseRecorder.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}

	var healthResponse HealthResponse
	if err := json.NewDecoder(responseRecorder.Body).Decode(&healthResponse); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if healthResponse.Status != healthStatusOK {
		t.Errorf("status field = %q, want %q", healthResponse.Status, healthStatusOK)
	}
}

func TestHealthRejectsWrongMethod(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodPost, "/health")

	if responseRecorder.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want %d", responseRecorder.Code, http.StatusMethodNotAllowed)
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

func TestReadyReflectsDraining(t *testing.T) {
	readiness := &Readiness{}
	router := NewRouter(Dependencies{
		WeatherLooker:  &fakeWeatherLooker{},
		Readiness:      readiness,
		MetricsHandler: http.NotFoundHandler(),
	})

	if code := serve(router, http.MethodGet, "/ready").Code; code != http.StatusOK {
		t.Errorf("before draining: status = %d, want %d", code, http.StatusOK)
	}

	readiness.StartDraining()
	responseRecorder := serve(router, http.MethodGet, "/ready")
	if responseRecorder.Code != http.StatusServiceUnavailable {
		t.Errorf("while draining: status = %d, want %d",
			responseRecorder.Code, http.StatusServiceUnavailable)
	}
	var healthResponse HealthResponse
	if err := json.NewDecoder(responseRecorder.Body).Decode(&healthResponse); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if healthResponse.Status != healthStatusDraining {
		t.Errorf("status field = %q, want %q", healthResponse.Status, healthStatusDraining)
	}

	if code := serve(router, http.MethodGet, "/health").Code; code != http.StatusOK {
		t.Errorf("liveness while draining: status = %d, want %d", code, http.StatusOK)
	}
}

func TestMetricsDelegatesToMetricsHandler(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/metrics")

	if responseRecorder.Code != http.StatusOK || responseRecorder.Body.String() != "fake_metric 1\n" {
		t.Errorf("GET /metrics = %d %q, want the metrics handler's output",
			responseRecorder.Code, responseRecorder.Body.String())
	}
}
