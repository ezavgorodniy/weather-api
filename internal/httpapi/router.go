// Package httpapi exposes the service over HTTP. The operations in api/openapi.yaml are served
// through the generated strict server in package openapi, so a handler that returns a status
// or body the specification does not declare fails to compile.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/httpapi/openapi"
	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// RouteWeather is the weather lookup's pattern, as the generated router registers it from
// api/openapi.yaml, and LocationPathValue its wildcard. A test checks both against the router.
const (
	RouteWeather      = "GET /weather/{location}"
	LocationPathValue = "location"
)

// Paths of the API documentation. They follow the Swagger convention shared by Swashbuckle
// and swaggo: the UI under /swagger/ and the document under a versioned path beside it.
const (
	pathDocumentation = "/swagger/"
	pathSpecification = "/swagger/v1/openapi.yaml"
	pathInitializer   = "/swagger/swagger-initializer.js"
	pathAssets        = "/swagger/assets/v" + swaggerUIVersion
)

// Routes outside the OpenAPI specification. The specified routes, such as
// "GET /weather/{location}", are registered by the generated code.
const (
	RouteMetrics            = "GET /metrics"
	RouteSpecification      = "GET " + pathSpecification
	RouteDocumentation      = "GET " + pathDocumentation + "{$}"
	RouteDocumentationIndex = "GET " + pathDocumentation + "index.html"
	RouteInitializer        = "GET " + pathInitializer
	// RouteAssets matches one file name, so the directory itself is never listed.
	RouteAssets = "GET " + pathAssets + "/{file}"
	// RouteDocumentationBare redirects /swagger to /swagger/, the address people type.
	RouteDocumentationBare = "GET /swagger"
)

// WeatherLooker is what the weather handler needs from the domain layer. weather.Service
// satisfies it; tests substitute a fake.
type WeatherLooker interface {
	Lookup(ctx context.Context, location string) (weather.Report, error)
}

// ReadinessChecker reports whether the service is draining for shutdown. Ready is false once
// draining starts.
type ReadinessChecker interface {
	Ready() bool
}

// HealthReporter reports the latest dependency health. health.Checker satisfies it.
type HealthReporter interface {
	Report() health.Report
}

// Readiness is a ReadinessChecker that is ready until StartDraining is called. The zero value
// is ready and safe for concurrent use.
type Readiness struct {
	draining atomic.Bool
}

var _ ReadinessChecker = (*Readiness)(nil)

// Ready reports false once draining has started.
func (readiness *Readiness) Ready() bool {
	return !readiness.draining.Load()
}

// StartDraining marks the service not ready, so load balancers stop sending it new requests
// while in-flight ones finish.
func (readiness *Readiness) StartDraining() {
	readiness.draining.Store(true)
}

// Dependencies are the collaborators the routes delegate to.
type Dependencies struct {
	WeatherLooker  WeatherLooker
	Readiness      ReadinessChecker
	Health         HealthReporter
	MetricsHandler http.Handler
	// Logger receives failures that happen outside the handlers, such as a response that
	// cannot be encoded.
	Logger *slog.Logger
}

// NewRouter returns an http.ServeMux with every route the service exposes.
func NewRouter(dependencies Dependencies) *http.ServeMux {
	router := http.NewServeMux()

	strictHandler := openapi.NewStrictHandlerWithOptions(&apiServer{
		weatherLooker: dependencies.WeatherLooker,
		readiness:     dependencies.Readiness,
		health:        dependencies.Health,
	}, nil, openapi.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  requestErrorWriter(dependencies.Logger),
		ResponseErrorHandlerFunc: responseErrorWriter(dependencies.Logger),
	})
	openapi.HandlerWithOptions(strictHandler, openapi.StdHTTPServerOptions{
		BaseRouter:       router,
		ErrorHandlerFunc: requestErrorWriter(dependencies.Logger),
	})

	router.Handle(RouteMetrics, dependencies.MetricsHandler)
	router.HandleFunc(RouteSpecification, serveSpecification)
	router.HandleFunc(RouteInitializer, serveSwaggerInitializer)
	router.Handle(RouteAssets, newSwaggerUIAssetHandler())
	documentation := &documentationHandler{
		template:           swaggerUITemplate,
		page:               documentationPage(),
		writeResponseError: responseErrorWriter(dependencies.Logger),
	}
	router.Handle(RouteDocumentation, documentation)
	router.Handle(RouteDocumentationIndex, documentation)
	router.Handle(RouteDocumentationBare,
		http.RedirectHandler(pathDocumentation, http.StatusMovedPermanently))
	return router
}

// errorWriter answers a request that failed outside a handler.
type errorWriter func(responseWriter http.ResponseWriter, request *http.Request, err error)

// requestErrorWriter answers a request the generated code could not decode, such as a
// malformed parameter, with a fixed message: the decoder's error can quote the input.
func requestErrorWriter(logger *slog.Logger) errorWriter {
	return func(responseWriter http.ResponseWriter, request *http.Request, err error) {
		logger.InfoContext(request.Context(), "request rejected", slog.String("error", err.Error()))
		writeJSON(responseWriter, http.StatusBadRequest, openapi.ErrorResponse{
			Error: openapi.ErrorDetail{
				Code:    openapi.InvalidLocation,
				Message: "the request parameters are malformed",
			},
		})
	}
}

// responseErrorWriter answers when a response cannot be produced. The cause is logged, not
// sent to the client.
func responseErrorWriter(logger *slog.Logger) errorWriter {
	return func(responseWriter http.ResponseWriter, request *http.Request, err error) {
		logger.ErrorContext(request.Context(), "response failed", slog.String("error", err.Error()))
		writeJSON(responseWriter, http.StatusInternalServerError, internalErrorResponse())
	}
}

func internalErrorResponse() openapi.ErrorResponse {
	return openapi.ErrorResponse{
		Error: openapi.ErrorDetail{Code: openapi.InternalError, Message: "internal error"},
	}
}

// writeJSON writes body as JSON with the given status code, for responses produced outside
// the generated handlers. Encoding errors are ignored because the status line has already
// been sent and the client connection is the only thing that can fail at that point.
func writeJSON(responseWriter http.ResponseWriter, statusCode int, body any) {
	responseWriter.Header().Set("Content-Type", "application/json")
	responseWriter.WriteHeader(statusCode)
	_ = json.NewEncoder(responseWriter).Encode(body)
}
