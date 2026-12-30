package weather

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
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

// Invisible characters rejected in a location besides control and bidirectional-text
// characters. They are used to make different strings look identical; place names need none.
const (
	zeroWidthSpace = '\u200B'
	byteOrderMark  = '\uFEFF'
)

// normalizeLocation trims surrounding whitespace, normalizes to Unicode NFC, and rejects input
// that is empty, overlong, not valid UTF-8, or contains control or invisible formatting
// characters, before it is sent or stored anywhere. Databases reject or silently truncate
// invalid UTF-8, and bidirectional-text controls can make logged text read differently from
// what it is.
//
// Apostrophes, hyphens, and the zero-width non-joiner stay allowed: they appear in real place
// names, such as O'Fallon or Persian names. Storage must use bound parameters, not escaping.
func normalizeLocation(rawLocation string) (string, error) {
	if !utf8.ValidString(rawLocation) {
		return "", fmt.Errorf("%w: not valid UTF-8", ErrInvalidLocation)
	}
	// NFC gives each character one encoding, so "Zürich" typed with a combining diaeresis and
	// with a precomposed ü are the same query, upstream and as a cache key.
	locationQuery := norm.NFC.String(strings.TrimSpace(rawLocation))
	if locationQuery == "" {
		return "", fmt.Errorf("%w: must not be empty", ErrInvalidLocation)
	}
	if utf8.RuneCountInString(locationQuery) > MaxLocationLength {
		return "", fmt.Errorf("%w: longer than %d characters", ErrInvalidLocation, MaxLocationLength)
	}
	if strings.IndexFunc(locationQuery, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%w: contains control characters", ErrInvalidLocation)
	}
	if strings.IndexFunc(locationQuery, isInvisibleFormatting) >= 0 {
		return "", fmt.Errorf("%w: contains invisible formatting characters", ErrInvalidLocation)
	}
	return locationQuery, nil
}

// isInvisibleFormatting reports bidirectional-text controls, such as U+202E RIGHT-TO-LEFT
// OVERRIDE, and the other invisible characters rejected in a location.
func isInvisibleFormatting(character rune) bool {
	return unicode.Is(unicode.Bidi_Control, character) ||
		character == zeroWidthSpace || character == byteOrderMark
}
