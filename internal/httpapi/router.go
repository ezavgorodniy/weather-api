// Package httpapi exposes the service over HTTP: routing, handlers, and JSON responses.
package httpapi

import (
	"encoding/json"
	"net/http"
)

// Route patterns served by the router. They use the Go 1.22+ ServeMux method and wildcard
// syntax, so the router rejects wrong methods with 405 without extra code.
const (
	RouteHealth = "GET /health"
)

// HealthResponse is the body returned by the liveness endpoint.
type HealthResponse struct {
	Status string `json:"status"`
}

// healthStatusOK is reported while the process is able to serve requests.
const healthStatusOK = "ok"

// NewRouter returns the HTTP handler for every route the service exposes.
func NewRouter() http.Handler {
	router := http.NewServeMux()
	router.HandleFunc(RouteHealth, handleHealth)
	return router
}

// handleHealth reports liveness. It deliberately checks nothing external: a failing
// dependency must not make an orchestrator restart a process that is otherwise healthy.
func handleHealth(responseWriter http.ResponseWriter, _ *http.Request) {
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
