package httpapi

import (
	"context"

	"github.com/ezavgorodniy/weather-api/internal/health"
	"github.com/ezavgorodniy/weather-api/internal/httpapi/openapi"
)

// apiServer implements the operations in api/openapi.yaml.
type apiServer struct {
	weatherLooker WeatherLooker
	readiness     ReadinessChecker
	health        HealthReporter
}

var _ openapi.StrictServerInterface = (*apiServer)(nil)

// GetLiveness reports that the process is running. It deliberately checks nothing external:
// orchestrators restart a container whose liveness fails, and restarting every replica
// because Open-Meteo is down would fix nothing.
func (*apiServer) GetLiveness(
	context.Context, openapi.GetLivenessRequestObject,
) (openapi.GetLivenessResponseObject, error) {
	return openapi.GetLiveness200JSONResponse{Status: openapi.Ok}, nil
}

// GetHealth reports the latest dependency probes: 200 while every dependency is up, 503
// otherwise. Only statuses and probe times are returned.
func (server *apiServer) GetHealth(
	context.Context, openapi.GetHealthRequestObject,
) (openapi.GetHealthResponseObject, error) {
	report := server.health.Report()
	response := openapi.HealthResponse{
		Status:       openapi.HealthStatus(report.Status),
		Dependencies: make(map[string]openapi.DependencyResult, len(report.Dependencies)),
	}
	for name, result := range report.Dependencies {
		// The probe error is not returned: it names internal addresses, and would name an API
		// key in a configured URL. It is logged when the status changes.
		dependency := openapi.DependencyResult{Status: openapi.HealthStatus(result.Status)}
		if !result.CheckedAt.IsZero() {
			dependency.CheckedAt = &result.CheckedAt
		}
		response.Dependencies[name] = dependency
	}

	if report.Status != health.StatusUp {
		return openapi.GetHealth503JSONResponse(response), nil
	}
	return openapi.GetHealth200JSONResponse(response), nil
}

// GetReadiness reports 200 while the service is not draining and its dependencies are up.
func (server *apiServer) GetReadiness(
	context.Context, openapi.GetReadinessRequestObject,
) (openapi.GetReadinessResponseObject, error) {
	switch {
	case !server.readiness.Ready():
		return openapi.GetReadiness503JSONResponse{Status: openapi.Draining}, nil
	case server.health.Report().Status != health.StatusUp:
		return openapi.GetReadiness503JSONResponse{Status: openapi.DependenciesUnavailable}, nil
	default:
		return openapi.GetReadiness200JSONResponse{Status: openapi.Ok}, nil
	}
}
