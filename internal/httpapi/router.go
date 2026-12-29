// Package httpapi exposes the service over HTTP: routing, handlers, and JSON responses.
package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// Route patterns served by the router. They use the Go 1.22+ ServeMux method and wildcard
// syntax, so the router rejects wrong methods with 405 without extra code.
const (
	RouteLiveness = "GET /livez"
	RouteHealth   = "GET /health"
	RouteReady    = "GET /ready"
	RouteMetrics  = "GET /metrics"
	RouteWeather  = "GET /weather/{location}"
)

// locationPathValue is the wildcard name in RouteWeather.
const locationPathValue = "location"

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

// StatusResponse is the body of the liveness and readiness endpoints.
type StatusResponse struct {
	Status string `json:"status"`
}

// Liveness and readiness statuses.
const (
	statusOK                      = "ok"
	statusDraining                = "draining"
	statusDependenciesUnavailable = "dependencies_unavailable"
)

// HealthResponse is the body of GET /health.
type HealthResponse struct {
	// Status is up, down, or unknown (before the first probe has finished).
	Status       health.Status                 `json:"status"`
	Dependencies map[string]DependencyResponse `json:"dependencies"`
}

// DependencyResponse is the latest probe result for one dependency.
type DependencyResponse struct {
	Status    health.Status `json:"status"`
	Error     string        `json:"error,omitempty"`
	CheckedAt *time.Time    `json:"checked_at,omitempty"`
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
	router.HandleFunc(RouteLiveness, handleLiveness)
	router.Handle(RouteHealth, &healthHandler{health: dependencies.Health})
	router.Handle(RouteReady, &readinessHandler{
		readiness: dependencies.Readiness,
		health:    dependencies.Health,
	})
	router.Handle(RouteMetrics, dependencies.MetricsHandler)
	router.Handle(RouteWeather, &weatherHandler{weatherLooker: dependencies.WeatherLooker})
	return router
}

// handleLiveness reports that the process is running. It deliberately checks nothing
// external: orchestrators restart a container whose liveness fails, and restarting every
// replica because Open-Meteo is down would fix nothing.
func handleLiveness(responseWriter http.ResponseWriter, _ *http.Request) {
	writeJSON(responseWriter, http.StatusOK, StatusResponse{Status: statusOK})
}

// healthHandler serves RouteHealth: 200 while every dependency is up, 503 otherwise.
type healthHandler struct {
	health HealthReporter
}

var _ http.Handler = (*healthHandler)(nil)

func (handler *healthHandler) ServeHTTP(responseWriter http.ResponseWriter, _ *http.Request) {
	report := handler.health.Report()
	response := HealthResponse{
		Status:       report.Status,
		Dependencies: make(map[string]DependencyResponse, len(report.Dependencies)),
	}
	for name, result := range report.Dependencies {
		dependency := DependencyResponse{Status: result.Status, Error: result.Error}
		if !result.CheckedAt.IsZero() {
			dependency.CheckedAt = &result.CheckedAt
		}
		response.Dependencies[name] = dependency
	}

	statusCode := http.StatusOK
	if report.Status != health.StatusUp {
		statusCode = http.StatusServiceUnavailable
	}
	writeJSON(responseWriter, statusCode, response)
}

// readinessHandler serves RouteReady: 200 while the service is not draining and its
// dependencies are up, 503 otherwise.
type readinessHandler struct {
	readiness ReadinessChecker
	health    HealthReporter
}

var _ http.Handler = (*readinessHandler)(nil)

func (handler *readinessHandler) ServeHTTP(responseWriter http.ResponseWriter, _ *http.Request) {
	switch {
	case !handler.readiness.Ready():
		writeJSON(responseWriter, http.StatusServiceUnavailable,
			StatusResponse{Status: statusDraining})
	case handler.health.Report().Status != health.StatusUp:
		writeJSON(responseWriter, http.StatusServiceUnavailable,
			StatusResponse{Status: statusDependenciesUnavailable})
	default:
		writeJSON(responseWriter, http.StatusOK, StatusResponse{Status: statusOK})
	}
}

// writeJSON writes body as JSON with the given status code. Encoding errors are ignored
// because the status line has already been sent and the client connection is the only
// thing that can fail at that point.
func writeJSON(responseWriter http.ResponseWriter, statusCode int, body any) {
	responseWriter.Header().Set("Content-Type", "application/json")
	responseWriter.WriteHeader(statusCode)
	_ = json.NewEncoder(responseWriter).Encode(body)
}
