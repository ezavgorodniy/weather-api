package httpapi

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ezavgorodniy/weather-api/api"
	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/httpapi/openapi"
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

// testRouter builds a router with looker and healthy, ready defaults for the rest.
func testRouter(looker WeatherLooker) http.Handler {
	return NewRouter(Dependencies{
		WeatherLooker: looker,
		Readiness:     &Readiness{},
		Health:        &fakeHealth{report: healthyReport()},
		MetricsHandler: http.HandlerFunc(func(responseWriter http.ResponseWriter, _ *http.Request) {
			_, _ = responseWriter.Write([]byte("fake_metric 1\n"))
		}),
		Logger: slog.New(slog.DiscardHandler),
	})
}

func serve(handler http.Handler, method, target string) *httptest.ResponseRecorder {
	responseRecorder := httptest.NewRecorder()
	handler.ServeHTTP(responseRecorder, httptest.NewRequest(method, target, nil))
	return responseRecorder
}

func decodeBody(t *testing.T, responseRecorder *httptest.ResponseRecorder, target any) {
	t.Helper()
	if contentType := responseRecorder.Header().Get("Content-Type"); contentType !=
		"application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
	if err := json.NewDecoder(responseRecorder.Body).Decode(target); err != nil {
		t.Fatalf("decode body: %v", err)
	}
}

func TestLivenessReturnsOK(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/livez")

	if responseRecorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", responseRecorder.Code, http.StatusOK)
	}
	var statusResponse openapi.StatusResponse
	decodeBody(t, responseRecorder, &statusResponse)
	if statusResponse.Status != openapi.Ok {
		t.Errorf("status field = %q, want %q", statusResponse.Status, openapi.Ok)
	}
}

func TestWrongMethodIsRejected(t *testing.T) {
	for _, target := range []string{"/livez", "/weather/London"} {
		responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodPost, target)
		if responseRecorder.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s status = %d, want %d",
				target, responseRecorder.Code, http.StatusMethodNotAllowed)
		}
	}
}

func TestUnknownRouteReturnsNotFound(t *testing.T) {
	for _, target := range []string{"/nope", "/weather/"} {
		responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, target)
		if responseRecorder.Code != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want %d", target, responseRecorder.Code, http.StatusNotFound)
		}
	}
}

func TestHealthReportsDependencies(t *testing.T) {
	checkedAt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	testCases := []struct {
		name           string
		result         health.DependencyResult
		overall        health.Status
		wantStatusCode int
	}{
		{
			name:           "up",
			result:         health.DependencyResult{Status: health.StatusUp, CheckedAt: checkedAt},
			overall:        health.StatusUp,
			wantStatusCode: http.StatusOK,
		},
		{
			name: "down",
			result: health.DependencyResult{
				Status: health.StatusDown, Error: "status 503", CheckedAt: checkedAt,
			},
			overall:        health.StatusDown,
			wantStatusCode: http.StatusServiceUnavailable,
		},
		{
			name:           "unknown",
			result:         health.DependencyResult{Status: health.StatusUnknown},
			overall:        health.StatusUnknown,
			wantStatusCode: http.StatusServiceUnavailable,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			router := NewRouter(Dependencies{
				Readiness: &Readiness{},
				Health: &fakeHealth{report: health.Report{
					Status: testCase.overall,
					Dependencies: map[string]health.DependencyResult{
						"open_meteo_forecast": testCase.result,
					},
				}},
				MetricsHandler: http.NotFoundHandler(),
				Logger:         slog.New(slog.DiscardHandler),
			})
			responseRecorder := serve(router, http.MethodGet, "/health")
			if responseRecorder.Code != testCase.wantStatusCode {
				t.Errorf("status = %d, want %d", responseRecorder.Code, testCase.wantStatusCode)
			}

			// Probe errors name internal addresses, so they must never reach the body.
			if strings.Contains(responseRecorder.Body.String(), "status 503") {
				t.Errorf("body = %s, want no probe error text", responseRecorder.Body)
			}
			var healthResponse openapi.HealthResponse
			decodeBody(t, responseRecorder, &healthResponse)
			got := healthResponse.Dependencies["open_meteo_forecast"]
			if string(healthResponse.Status) != string(testCase.overall) ||
				string(got.Status) != string(testCase.result.Status) {
				t.Errorf("body = %+v, want it to mirror the report", healthResponse)
			}

			if (got.CheckedAt == nil) != testCase.result.CheckedAt.IsZero() {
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
		wantStatus     openapi.StatusResponseStatus
	}{
		{"ready", false, health.StatusUp, http.StatusOK, openapi.Ok},
		{"draining", true, health.StatusUp, http.StatusServiceUnavailable, openapi.Draining},
		{"dependency down", false, health.StatusDown, http.StatusServiceUnavailable,
			openapi.DependenciesUnavailable},
		{"dependency unknown", false, health.StatusUnknown, http.StatusServiceUnavailable,
			openapi.DependenciesUnavailable},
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
				Logger:         slog.New(slog.DiscardHandler),
			})

			responseRecorder := serve(router, http.MethodGet, "/ready")
			var statusResponse openapi.StatusResponse
			decodeBody(t, responseRecorder, &statusResponse)
			if responseRecorder.Code != testCase.wantStatusCode ||
				statusResponse.Status != testCase.wantStatus {
				t.Errorf("GET /ready = %d %q, want %d %q", responseRecorder.Code,
					statusResponse.Status, testCase.wantStatusCode, testCase.wantStatus)
			}
		})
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

	var weatherResponse openapi.WeatherResponse
	decodeBody(t, responseRecorder, &weatherResponse)
	if weatherResponse.Location.Region == nil || *weatherResponse.Location.Region != "São Paulo" {
		t.Errorf("region = %v, want São Paulo", weatherResponse.Location.Region)
	}
	weatherResponse.Location.Region = nil
	want := newWeatherResponse(looker.report)
	want.Location.Region = nil
	if weatherResponse != want {
		t.Errorf("body = %+v, want %+v", weatherResponse, want)
	}
}

func TestWeatherOmitsEmptyRegion(t *testing.T) {
	looker := &fakeWeatherLooker{report: weather.Report{Location: weather.Location{Name: "Nauru"}}}
	responseRecorder := serve(testRouter(looker), http.MethodGet, "/weather/Nauru")

	if strings.Contains(responseRecorder.Body.String(), `"region"`) {
		t.Errorf("body = %s, want no region field", responseRecorder.Body)
	}
}

func TestWeatherMapsErrorsToStatusCodes(t *testing.T) {
	testCases := []struct {
		name           string
		lookupError    error
		wantStatusCode int
		wantErrorCode  openapi.ErrorDetailCode
	}{
		{
			name:           "invalid location",
			lookupError:    fmt.Errorf("%w: must not be empty", weather.ErrInvalidLocation),
			wantStatusCode: http.StatusBadRequest,
			wantErrorCode:  openapi.InvalidLocation,
		},
		{
			name:           "not found",
			lookupError:    fmt.Errorf("geocode: %w", weather.ErrLocationNotFound),
			wantStatusCode: http.StatusNotFound,
			wantErrorCode:  openapi.LocationNotFound,
		},
		{
			name:           "upstream timeout",
			lookupError:    fmt.Errorf("forecast: %w", weather.ErrUpstreamTimeout),
			wantStatusCode: http.StatusGatewayTimeout,
			wantErrorCode:  openapi.UpstreamTimeout,
		},
		{
			name:           "upstream unavailable",
			lookupError:    fmt.Errorf("forecast: %w: status 500", weather.ErrUpstreamUnavailable),
			wantStatusCode: http.StatusBadGateway,
			wantErrorCode:  openapi.UpstreamUnavailable,
		},
		{
			name:           "unexpected",
			lookupError:    errors.New("something else"),
			wantStatusCode: http.StatusInternalServerError,
			wantErrorCode:  openapi.InternalError,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			looker := &fakeWeatherLooker{err: testCase.lookupError}
			responseRecorder := serve(testRouter(looker), http.MethodGet, "/weather/anywhere")

			if responseRecorder.Code != testCase.wantStatusCode {
				t.Errorf("status = %d, want %d", responseRecorder.Code, testCase.wantStatusCode)
			}
			var errorResponse openapi.ErrorResponse
			decodeBody(t, responseRecorder, &errorResponse)
			if errorResponse.Error.Code != testCase.wantErrorCode {
				t.Errorf("error code = %q, want %q", errorResponse.Error.Code, testCase.wantErrorCode)
			}
			if errorResponse.Error.Message == "" {
				t.Error("error message is empty")
			}
		})
	}
}

func TestGeneratedCodeErrorHandlersUseAPIErrorFormat(t *testing.T) {
	testCases := []struct {
		name           string
		newWriter      func(*slog.Logger) errorWriter
		wantStatusCode int
		wantErrorCode  openapi.ErrorDetailCode
		wantMessage    string
		wantLogLevel   string
	}{
		{
			name:           "request",
			newWriter:      requestErrorWriter,
			wantStatusCode: http.StatusBadRequest,
			wantErrorCode:  openapi.InvalidLocation,
			wantMessage:    "the request parameters are malformed",
			wantLogLevel:   "INFO",
		},
		{
			name:           "response",
			newWriter:      responseErrorWriter,
			wantStatusCode: http.StatusInternalServerError,
			wantErrorCode:  openapi.InternalError,
			wantMessage:    "internal error",
			wantLogLevel:   "ERROR",
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			logOutput := &bytes.Buffer{}
			writeError := testCase.newWriter(slog.New(slog.NewJSONHandler(logOutput, nil)))
			responseRecorder := httptest.NewRecorder()
			writeError(responseRecorder, httptest.NewRequest(http.MethodGet, "/", nil),
				errors.New("decoder quoted <input>"))

			var errorResponse openapi.ErrorResponse
			decodeBody(t, responseRecorder, &errorResponse)
			if responseRecorder.Code != testCase.wantStatusCode ||
				errorResponse.Error.Code != testCase.wantErrorCode ||
				errorResponse.Error.Message != testCase.wantMessage {
				t.Errorf("got %d %+v, want %d %s %q", responseRecorder.Code, errorResponse,
					testCase.wantStatusCode, testCase.wantErrorCode, testCase.wantMessage)
			}
			logLine := logOutput.String()
			if !strings.Contains(logLine, `"level":"`+testCase.wantLogLevel+`"`) ||
				!strings.Contains(logLine, "decoder quoted <input>") {
				t.Errorf("log = %q, want the cause at %s", logLine, testCase.wantLogLevel)
			}
		})
	}
}

func TestMetricsDelegatesToMetricsHandler(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/metrics")

	if responseRecorder.Code != http.StatusOK || responseRecorder.Body.String() != "fake_metric 1\n" {
		t.Errorf("GET /metrics = %d %q, want the metrics handler's output",
			responseRecorder.Code, responseRecorder.Body.String())
	}
}

func TestSpecificationIsServed(t *testing.T) {
	specification := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet,
		"/swagger/v1/openapi.yaml")
	if specification.Code != http.StatusOK ||
		specification.Header().Get("Content-Type") != "application/yaml" ||
		specification.Body.String() != api.Specification() {
		t.Errorf("GET /swagger/v1/openapi.yaml = %d %q, want the embedded specification",
			specification.Code, specification.Header().Get("Content-Type"))
	}
}

func TestDocumentationIsServed(t *testing.T) {
	for _, target := range []string{"/swagger/", "/swagger/index.html"} {
		documentation := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, target)
		// Attribute values are entity-encoded, so compare against what a browser decodes.
		body := html.UnescapeString(documentation.Body.String())
		page := documentationPage()
		if documentation.Code != http.StatusOK ||
			documentation.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
			!strings.Contains(body, `data-specification-url="/swagger/v1/openapi.yaml"`) ||
			!strings.Contains(body, `<script src="/swagger/swagger-initializer.js">`) ||
			strings.Contains(body, "SwaggerUIBundle(") ||
			documentation.Header().Get("Content-Security-Policy") !=
				documentationContentSecurityPolicy ||
			!strings.Contains(body, page.AssetBaseURL+"/swagger-ui-bundle.js") ||
			!strings.Contains(body, `integrity="`+page.ScriptIntegrity+`"`) ||
			!strings.Contains(body, `integrity="`+page.StylesheetIntegrity+`"`) {
			t.Errorf("GET %s = %d, want a Swagger UI page with pinned, hashed assets",
				target, documentation.Code)
		}
	}
}

func TestDocumentationRedirectsBarePath(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/swagger")
	if responseRecorder.Code != http.StatusMovedPermanently ||
		responseRecorder.Header().Get("Location") != "/swagger/" {
		t.Errorf("GET /swagger = %d to %q, want 301 to /swagger/",
			responseRecorder.Code, responseRecorder.Header().Get("Location"))
	}
}

func TestDocumentationSubtreeHasNoOtherPages(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet, "/swagger/other")
	if responseRecorder.Code != http.StatusNotFound {
		t.Errorf("GET /swagger/other = %d, want 404", responseRecorder.Code)
	}
}

func TestDocumentationPageIsEscaped(t *testing.T) {
	page := documentationPage()
	page.Title = `<script>alert("title")</script>`
	page.SpecificationURL = `"); alert("url`
	handler := &documentationHandler{
		template:           swaggerUITemplate,
		page:               page,
		writeResponseError: responseErrorWriter(slog.New(slog.DiscardHandler)),
	}

	body := serve(handler, http.MethodGet, "/swagger/").Body.String()
	if strings.Contains(body, `<script>alert("title")`) || strings.Contains(body, `"); alert("url`) {
		t.Errorf("page = %s, want both values escaped for their context", body)
	}
}

func TestDocumentationTemplateFailureIsInternalError(t *testing.T) {
	brokenTemplate := template.Must(template.New("broken").Parse("{{.NoSuchField}}"))
	handler := &documentationHandler{
		template:           brokenTemplate,
		page:               documentationPage(),
		writeResponseError: responseErrorWriter(slog.New(slog.DiscardHandler)),
	}

	responseRecorder := serve(handler, http.MethodGet, "/swagger/")
	var errorResponse openapi.ErrorResponse
	decodeBody(t, responseRecorder, &errorResponse)
	if responseRecorder.Code != http.StatusInternalServerError ||
		errorResponse.Error.Code != openapi.InternalError {
		t.Errorf("got %d %+v, want a JSON 500", responseRecorder.Code, errorResponse)
	}
}

func TestSwaggerInitializerIsServed(t *testing.T) {
	responseRecorder := serve(testRouter(&fakeWeatherLooker{}), http.MethodGet,
		"/swagger/swagger-initializer.js")
	if responseRecorder.Code != http.StatusOK ||
		responseRecorder.Header().Get("Content-Type") != "text/javascript; charset=utf-8" ||
		!strings.Contains(responseRecorder.Body.String(), "dataset.specificationUrl") {
		t.Errorf("GET /swagger/swagger-initializer.js = %d %q, want the initializer script",
			responseRecorder.Code, responseRecorder.Header().Get("Content-Type"))
	}
}

func TestSecurityHeadersAreSetAndReplaceable(t *testing.T) {
	handler := SecurityHeaders(http.HandlerFunc(
		func(responseWriter http.ResponseWriter, request *http.Request) {
			if request.URL.Path == "/page" {
				responseWriter.Header().Set("Content-Security-Policy", "default-src 'self'")
			}
		}))

	headers := serve(handler, http.MethodGet, "/api").Header()
	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": apiContentSecurityPolicy,
	}
	for name, wantValue := range want {
		if headers.Get(name) != wantValue {
			t.Errorf("%s = %q, want %q", name, headers.Get(name), wantValue)
		}
	}
	if policy := serve(handler, http.MethodGet, "/page").Header().Get(
		"Content-Security-Policy"); policy != "default-src 'self'" {
		t.Errorf("handler policy = %q, want the handler's own policy to win", policy)
	}
}

func TestVendoredSwaggerUIMatchesPinnedIntegrity(t *testing.T) {
	page := documentationPage()
	pinned := map[string]string{
		"static/swagger-ui/swagger-ui.css":       page.StylesheetIntegrity,
		"static/swagger-ui/swagger-ui-bundle.js": page.ScriptIntegrity,
	}
	for path, wantIntegrity := range pinned {
		content, err := swaggerUIFiles.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		digest := sha512.Sum384(content)
		gotIntegrity := "sha384-" + base64.StdEncoding.EncodeToString(digest[:])
		if gotIntegrity != wantIntegrity {
			t.Errorf("%s has integrity %s, but docs.go pins %s; rerun "+
				"scripts/vendor-swagger-ui.sh and copy its hashes", path, gotIntegrity, wantIntegrity)
		}
	}

	version, err := swaggerUIFiles.ReadFile("static/swagger-ui/VERSION")
	if err != nil || strings.TrimSpace(string(version)) != swaggerUIVersion {
		t.Errorf("VERSION = %q, %v; want %s", version, err, swaggerUIVersion)
	}
}

func TestSwaggerUIAssetsAreServedAndCached(t *testing.T) {
	router := testRouter(&fakeWeatherLooker{})
	assets := map[string]string{
		"swagger-ui-bundle.js": "text/javascript; charset=utf-8",
		"swagger-ui.css":       "text/css; charset=utf-8",
	}
	for file, wantContentType := range assets {
		responseRecorder := serve(router, http.MethodGet, pathAssets+"/"+file)
		if responseRecorder.Code != http.StatusOK ||
			responseRecorder.Header().Get("Content-Type") != wantContentType ||
			responseRecorder.Header().Get("Cache-Control") != assetCacheControl {
			t.Errorf("GET %s = %d %q %q, want 200 %q, cached", file, responseRecorder.Code,
				responseRecorder.Header().Get("Content-Type"),
				responseRecorder.Header().Get("Cache-Control"), wantContentType)
		}
	}
	for _, target := range []string{pathAssets + "/", pathAssets + "/missing.js"} {
		if code := serve(router, http.MethodGet, target).Code; code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, code)
		}
	}
}

func TestRouteWeatherMatchesTheGeneratedRouter(t *testing.T) {
	var pattern, location string
	inspect := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(responseWriter http.ResponseWriter, request *http.Request) {
			next.ServeHTTP(responseWriter, request)
			pattern, location = request.Pattern, request.PathValue(LocationPathValue)
		})
	}
	inspect(testRouter(&fakeWeatherLooker{})).ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/weather/Lisbon", nil))

	if pattern != RouteWeather || location != "Lisbon" {
		t.Errorf("pattern %q with location %q, want %q with Lisbon", pattern, location, RouteWeather)
	}
}
