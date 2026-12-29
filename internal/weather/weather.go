// Package weather holds the domain model for current-weather lookups and the service that
// performs them. It knows nothing about HTTP or any particular vendor: providers plug in
// through the Geocoder and ConditionsFetcher interfaces.
package weather

import (
	"context"
	"errors"
	"time"
)

// Errors callers match with errors.Is to decide how to respond. Providers wrap these
// sentinels so the HTTP layer never needs to know which vendor produced a failure.
var (
	// ErrInvalidLocation means the requested location string is unusable as a query.
	ErrInvalidLocation = errors.New("invalid location")
	// ErrLocationNotFound means the provider has no place matching the requested name.
	ErrLocationNotFound = errors.New("location not found")
	// ErrUpstreamUnavailable means the provider failed or returned an unusable response.
	ErrUpstreamUnavailable = errors.New("upstream unavailable")
	// ErrUpstreamTimeout means the provider did not answer within the allowed time.
	ErrUpstreamTimeout = errors.New("upstream timeout")
)

// Location is a place resolved from a user-supplied name.
type Location struct {
	Name      string
	Region    string
	Country   string
	Latitude  float64
	Longitude float64
	Timezone  string
}

// Conditions are the weather observations at one point in time.
type Conditions struct {
	ObservedAt                 time.Time
	TemperatureCelsius         float64
	ApparentTemperatureCelsius float64
	RelativeHumidityPercent    float64
	WindSpeedKilometersPerHour float64
	WindDirectionDegrees       float64
	// WeatherCode is a WMO 4677 present-weather code, as used by most weather APIs.
	WeatherCode int
	// Description is the human-readable meaning of WeatherCode.
	Description string
}

// Report is the answer to a lookup: where, and what the weather is there now.
type Report struct {
	Location Location
	Current  Conditions
}

// Geocoder resolves a free-text place name to a Location. Implementations return an error
// wrapping ErrLocationNotFound when nothing matches.
type Geocoder interface {
	Geocode(ctx context.Context, name string) (Location, error)
}

// ConditionsFetcher returns the current conditions at a coordinate.
type ConditionsFetcher interface {
	CurrentConditions(ctx context.Context, latitude, longitude float64) (Conditions, error)
}
