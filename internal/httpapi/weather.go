package httpapi

import (
	"context"
	"errors"

	"github.com/ezavgorodniy/weather-api/internal/httpapi/openapi"
	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// GetWeather looks up the current weather. Each failure maps to one of the error statuses the
// specification declares.
func (server *apiServer) GetWeather(
	ctx context.Context, request openapi.GetWeatherRequestObject,
) (openapi.GetWeatherResponseObject, error) {
	report, err := server.weatherLooker.Lookup(ctx, request.Location)
	if err != nil {
		return lookupErrorResponse(err), nil
	}
	return openapi.GetWeather200JSONResponse(newWeatherResponse(report)), nil
}

// lookupErrorResponse maps a domain error to a response with a client-safe message. Messages
// for upstream failures are generic on purpose: vendor error text is for logs, not for API
// clients.
func lookupErrorResponse(err error) openapi.GetWeatherResponseObject {
	switch {
	case errors.Is(err, weather.ErrInvalidLocation):
		return openapi.GetWeather400JSONResponse{ErrorJSONResponse: openapi.ErrorJSONResponse{
			Error: openapi.ErrorDetail{Code: openapi.InvalidLocation, Message: err.Error()},
		}}
	case errors.Is(err, weather.ErrLocationNotFound):
		return openapi.GetWeather404JSONResponse{Error: openapi.ErrorDetail{
			Code:    openapi.LocationNotFound,
			Message: "no place matches the requested location",
		}}
	case errors.Is(err, weather.ErrUpstreamTimeout):
		return openapi.GetWeather504JSONResponse{Error: openapi.ErrorDetail{
			Code:    openapi.UpstreamTimeout,
			Message: "the weather provider did not respond in time",
		}}
	case errors.Is(err, weather.ErrUpstreamUnavailable):
		return openapi.GetWeather502JSONResponse{Error: openapi.ErrorDetail{
			Code:    openapi.UpstreamUnavailable,
			Message: "the weather provider is unavailable",
		}}
	default:
		return openapi.GetWeather500JSONResponse(internalErrorResponse())
	}
}

// newWeatherResponse converts a domain report to its wire format.
func newWeatherResponse(report weather.Report) openapi.WeatherResponse {
	location := openapi.Location{
		Name:      report.Location.Name,
		Country:   report.Location.Country,
		Latitude:  report.Location.Latitude,
		Longitude: report.Location.Longitude,
		Timezone:  report.Location.Timezone,
	}
	if report.Location.Region != "" {
		location.Region = &report.Location.Region
	}
	return openapi.WeatherResponse{
		Location: location,
		Current: openapi.Conditions{
			ObservedAt:                 report.Current.ObservedAt,
			TemperatureCelsius:         report.Current.TemperatureCelsius,
			ApparentTemperatureCelsius: report.Current.ApparentTemperatureCelsius,
			RelativeHumidityPercent:    report.Current.RelativeHumidityPercent,
			WindSpeedKmh:               report.Current.WindSpeedKilometersPerHour,
			WindDirectionDegrees:       report.Current.WindDirectionDegrees,
			WeatherCode:                report.Current.WeatherCode,
			Description:                report.Current.Description,
		},
	}
}
