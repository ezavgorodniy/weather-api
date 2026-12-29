package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// WeatherResponse is the body of a successful GET /weather/{location}. It is a separate type
// from weather.Report so the wire format can stay stable while the domain model changes.
type WeatherResponse struct {
	Location LocationResponse   `json:"location"`
	Current  ConditionsResponse `json:"current"`
}

// LocationResponse describes the place the lookup resolved to.
type LocationResponse struct {
	Name      string  `json:"name"`
	Region    string  `json:"region,omitempty"`
	Country   string  `json:"country"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Timezone  string  `json:"timezone"`
}

// ConditionsResponse describes the current weather. Field names carry their units.
type ConditionsResponse struct {
	ObservedAt                 time.Time `json:"observed_at"`
	TemperatureCelsius         float64   `json:"temperature_celsius"`
	ApparentTemperatureCelsius float64   `json:"apparent_temperature_celsius"`
	RelativeHumidityPercent    float64   `json:"relative_humidity_percent"`
	WindSpeedKilometersPerHour float64   `json:"wind_speed_kmh"`
	WindDirectionDegrees       float64   `json:"wind_direction_degrees"`
	WeatherCode                int       `json:"weather_code"`
	Description                string    `json:"description"`
}

// ErrorResponse is the body of every error the API returns.
type ErrorResponse struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail pairs a stable machine-readable code with a human-readable message.
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error codes clients can rely on.
const (
	ErrorCodeInvalidLocation     = "invalid_location"
	ErrorCodeLocationNotFound    = "location_not_found"
	ErrorCodeUpstreamTimeout     = "upstream_timeout"
	ErrorCodeUpstreamUnavailable = "upstream_unavailable"
	ErrorCodeInternal            = "internal_error"
)

// weatherHandler serves RouteWeather.
type weatherHandler struct {
	weatherLooker WeatherLooker
}

var _ http.Handler = (*weatherHandler)(nil)

func (handler *weatherHandler) ServeHTTP(
	responseWriter http.ResponseWriter, request *http.Request,
) {
	requestedLocation := request.PathValue(locationPathValue)
	report, err := handler.weatherLooker.Lookup(request.Context(), requestedLocation)
	if err != nil {
		statusCode, errorDetail := describeLookupError(err)
		writeJSON(responseWriter, statusCode, ErrorResponse{Error: errorDetail})
		return
	}
	writeJSON(responseWriter, http.StatusOK, newWeatherResponse(report))
}

// describeLookupError maps a domain error to a status code and a client-safe message.
// Messages for upstream failures are generic on purpose: vendor error text is for logs,
// not for API clients.
func describeLookupError(err error) (int, ErrorDetail) {
	switch {
	case errors.Is(err, weather.ErrInvalidLocation):
		return http.StatusBadRequest, ErrorDetail{Code: ErrorCodeInvalidLocation, Message: err.Error()}
	case errors.Is(err, weather.ErrLocationNotFound):
		return http.StatusNotFound, ErrorDetail{
			Code:    ErrorCodeLocationNotFound,
			Message: "no place matches the requested location",
		}
	case errors.Is(err, weather.ErrUpstreamTimeout):
		return http.StatusGatewayTimeout, ErrorDetail{
			Code:    ErrorCodeUpstreamTimeout,
			Message: "the weather provider did not respond in time",
		}
	case errors.Is(err, weather.ErrUpstreamUnavailable):
		return http.StatusBadGateway, ErrorDetail{
			Code:    ErrorCodeUpstreamUnavailable,
			Message: "the weather provider is unavailable",
		}
	default:
		return http.StatusInternalServerError, ErrorDetail{
			Code:    ErrorCodeInternal,
			Message: "internal error",
		}
	}
}

// newWeatherResponse converts a domain report to its wire format.
func newWeatherResponse(report weather.Report) WeatherResponse {
	return WeatherResponse{
		Location: LocationResponse{
			Name:      report.Location.Name,
			Region:    report.Location.Region,
			Country:   report.Location.Country,
			Latitude:  report.Location.Latitude,
			Longitude: report.Location.Longitude,
			Timezone:  report.Location.Timezone,
		},
		Current: ConditionsResponse{
			ObservedAt:                 report.Current.ObservedAt,
			TemperatureCelsius:         report.Current.TemperatureCelsius,
			ApparentTemperatureCelsius: report.Current.ApparentTemperatureCelsius,
			RelativeHumidityPercent:    report.Current.RelativeHumidityPercent,
			WindSpeedKilometersPerHour: report.Current.WindSpeedKilometersPerHour,
			WindDirectionDegrees:       report.Current.WindDirectionDegrees,
			WeatherCode:                report.Current.WeatherCode,
			Description:                report.Current.Description,
		},
	}
}
