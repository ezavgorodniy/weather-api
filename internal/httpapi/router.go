// Package httpapi exposes the service over HTTP. The operations in api/openapi.yaml are served
// through the generated strict server in package openapi, so a handler that returns a status
// or body the specification does not declare fails to compile.
package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"

	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/httpapi/openapi"
	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// Paths of the API documentation. They follow the Swagger convention shared by Swashbuckle
// and swaggo: the UI under /swagger/ and the document under a versioned path beside it.
const (
	pathDocumentation = "/swagger/"
	pathSpecification = "/swagger/v1/openapi.yaml"
)

// Routes outside the OpenAPI specification. The specified routes, such as
// "GET /weather/{location}", are registered by the generated code.
const (
	RouteMetrics            = "GET /metrics"
	RouteSpecification      = "GET " + pathSpecification
	RouteDocumentation      = "GET " + pathDocumentation + "{$}"
	RouteDocumentationIndex = "GET " + pathDocumentation + "index.html"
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
}

// NewRouter returns an http.ServeMux with every route the service exposes.
func NewRouter(dependencies Dependencies) *http.ServeMux {
	router := http.NewServeMux()

	strictHandler := openapi.NewStrictHandlerWithOptions(&apiServer{
		weatherLooker: dependencies.WeatherLooker,
		readiness:     dependencies.Readiness,
		health:        dependencies.Health,
	}, nil, openapi.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  writeRequestError,
		ResponseErrorHandlerFunc: writeResponseError,
	})
	openapi.HandlerWithOptions(strictHandler, openapi.StdHTTPServerOptions{
		BaseRouter:       router,
		ErrorHandlerFunc: writeRequestError,
	})

	router.Handle(RouteMetrics, dependencies.MetricsHandler)
	router.HandleFunc(RouteSpecification, serveSpecification)
	documentation := &documentationHandler{template: swaggerUITemplate, page: documentationPage()}
	router.Handle(RouteDocumentation, documentation)
	router.Handle(RouteDocumentationIndex, documentation)
	router.Handle(RouteDocumentationBare,
		http.RedirectHandler(pathDocumentation, http.StatusMovedPermanently))
	return router
}

// writeRequestError answers a request the generated code could not decode, such as a
// malformed parameter, in the API's error format.
func writeRequestError(responseWriter http.ResponseWriter, _ *http.Request, err error) {
	writeJSON(responseWriter, http.StatusBadRequest, openapi.ErrorResponse{
		Error: openapi.ErrorDetail{Code: openapi.InvalidLocation, Message: err.Error()},
	})
}

// writeResponseError answers when a handler fails to produce a response. The cause is not
// sent to the client.
func writeResponseError(responseWriter http.ResponseWriter, _ *http.Request, _ error) {
	writeJSON(responseWriter, http.StatusInternalServerError, internalErrorResponse())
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
