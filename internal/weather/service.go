package weather

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxLocationLength caps the location query, in characters. The longest place names in common
// use are well under this, and the cap keeps junk input from reaching the provider.
const MaxLocationLength = 100

// Service looks up current weather by place name.
type Service struct {
	geocoder          Geocoder
	conditionsFetcher ConditionsFetcher
}

// NewService returns a Service that resolves names with geocoder and reads conditions with
// conditionsFetcher. One vendor client usually provides both.
func NewService(geocoder Geocoder, conditionsFetcher ConditionsFetcher) *Service {
	return &Service{geocoder: geocoder, conditionsFetcher: conditionsFetcher}
}

// Lookup validates rawLocation, resolves it to a place, and returns the current weather there.
func (service *Service) Lookup(ctx context.Context, rawLocation string) (Report, error) {
	locationQuery, err := normalizeLocation(rawLocation)
	if err != nil {
		return Report{}, err
	}

	location, err := service.geocoder.Geocode(ctx, locationQuery)
	if err != nil {
		return Report{}, fmt.Errorf("geocode %q: %w", locationQuery, err)
	}

	conditions, err := service.conditionsFetcher.CurrentConditions(
		ctx, location.Latitude, location.Longitude)
	if err != nil {
		return Report{}, fmt.Errorf("current conditions for %q: %w", locationQuery, err)
	}
	conditions.Description = DescribeWeatherCode(conditions.WeatherCode)

	return Report{Location: location, Current: conditions}, nil
}

// normalizeLocation trims surrounding whitespace and rejects empty, overlong, or
// control-character input before it is sent anywhere.
func normalizeLocation(rawLocation string) (string, error) {
	locationQuery := strings.TrimSpace(rawLocation)
	if locationQuery == "" {
		return "", fmt.Errorf("%w: must not be empty", ErrInvalidLocation)
	}
	if utf8.RuneCountInString(locationQuery) > MaxLocationLength {
		return "", fmt.Errorf("%w: longer than %d characters", ErrInvalidLocation, MaxLocationLength)
	}
	if strings.IndexFunc(locationQuery, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%w: contains control characters", ErrInvalidLocation)
	}
	return locationQuery, nil
}
