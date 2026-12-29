// Package httpapi exposes the service over HTTP: routing, handlers, and JSON responses.
package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"

	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// Route patterns served by the router. They use the Go 1.22+ ServeMux method and wildcard
// syntax, so the router rejects wrong methods with 405 without extra code.
const (
	RouteHealth  = "GET /health"
	RouteReady   = "GET /ready"
	RouteMetrics = "GET /metrics"
	RouteWeather = "GET /weather/{location}"
)

// locationPathValue is the wildcard name in RouteWeather.
const locationPathValue = "location"

// WeatherLooker is what the weather handler needs from the domain layer. weather.Service
// satisfies it; tests substitute a fake.
type WeatherLooker interface {
	Lookup(ctx context.Context, location string) (weather.Report, error)
}

// ReadinessChecker reports whether the service should receive new traffic.
type ReadinessChecker interface {
	Ready() bool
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

// HealthResponse is the body returned by the liveness and readiness endpoints.
type HealthResponse struct {
	Status string `json:"status"`
}

// Health statuses.
const (
	healthStatusOK       = "ok"
	healthStatusDraining = "draining"
)

// Dependencies are the collaborators the routes delegate to.
type Dependencies struct {
	WeatherLooker  WeatherLooker
	Readiness      ReadinessChecker
	MetricsHandler http.Handler
}

// NewRouter returns an http.ServeMux with every route the service exposes.
func NewRouter(dependencies Dependencies) *http.ServeMux {
	router := http.NewServeMux()
	router.HandleFunc(RouteHealth, handleHealth)
	router.Handle(RouteReady, &readinessHandler{readiness: dependencies.Readiness})
	router.Handle(RouteMetrics, dependencies.MetricsHandler)
	router.Handle(RouteWeather, &weatherHandler{weatherLooker: dependencies.WeatherLooker})
	return router
}

// handleHealth reports liveness. It deliberately checks nothing external: a failing
// dependency must not make an orchestrator restart a process that is otherwise healthy.
func handleHealth(responseWriter http.ResponseWriter, _ *http.Request) {
	writeJSON(responseWriter, http.StatusOK, HealthResponse{Status: healthStatusOK})
}

// readinessHandler serves RouteReady: 200 while ready, 503 while draining.
type readinessHandler struct {
	readiness ReadinessChecker
}

var _ http.Handler = (*readinessHandler)(nil)

func (handler *readinessHandler) ServeHTTP(responseWriter http.ResponseWriter, _ *http.Request) {
	if !handler.readiness.Ready() {
		writeJSON(responseWriter, http.StatusServiceUnavailable,
			HealthResponse{Status: healthStatusDraining})
		return
	}
	writeJSON(responseWriter, http.StatusOK, HealthResponse{Status: healthStatusOK})
}

// writeJSON writes body as JSON with the given status code. Encoding errors are ignored
// because the status line has already been sent and the client connection is the only
// thing that can fail at that point.
func writeJSON(responseWriter http.ResponseWriter, statusCode int, body any) {
	responseWriter.Header().Set("Content-Type", "application/json")
	responseWriter.WriteHeader(statusCode)
	_ = json.NewEncoder(responseWriter).Encode(body)
}
