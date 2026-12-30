package weather

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeGeocoder records its input and returns a canned result.
type fakeGeocoder struct {
	location     Location
	err          error
	receivedName string
}

func (geocoder *fakeGeocoder) Geocode(_ context.Context, name string) (Location, error) {
	geocoder.receivedName = name
	return geocoder.location, geocoder.err
}

// fakeConditionsFetcher records its input and returns a canned result.
type fakeConditionsFetcher struct {
	conditions        Conditions
	err               error
	called            bool
	receivedLatitude  float64
	receivedLongitude float64
}

func (fetcher *fakeConditionsFetcher) CurrentConditions(
	_ context.Context, latitude, longitude float64,
) (Conditions, error) {
	fetcher.called = true
	fetcher.receivedLatitude = latitude
	fetcher.receivedLongitude = longitude
	return fetcher.conditions, fetcher.err
}

var (
	_ Geocoder          = (*fakeGeocoder)(nil)
	_ ConditionsFetcher = (*fakeConditionsFetcher)(nil)
)

func TestLookupReturnsReportWithDescription(t *testing.T) {
	london := Location{Name: "London", Country: "United Kingdom", Latitude: 51.5, Longitude: -0.12}
	observedAt := time.Date(2026, 12, 29, 22, 30, 0, 0, time.UTC)
	geocoder := &fakeGeocoder{location: london}
	fetcher := &fakeConditionsFetcher{conditions: Conditions{
		ObservedAt:         observedAt,
		TemperatureCelsius: 11,
		WeatherCode:        3,
	}}

	report, err := NewService(geocoder, fetcher).Lookup(context.Background(), "  London \t")
	if err != nil {
		t.Fatalf("Lookup() error = %v, want nil", err)
	}

	if geocoder.receivedName != "London" {
		t.Errorf("geocoder received %q, want trimmed %q", geocoder.receivedName, "London")
	}
	if fetcher.receivedLatitude != london.Latitude || fetcher.receivedLongitude != london.Longitude {
		t.Errorf("fetcher received (%v, %v), want (%v, %v)", fetcher.receivedLatitude,
			fetcher.receivedLongitude, london.Latitude, london.Longitude)
	}
	if report.Location != london {
		t.Errorf("Location = %+v, want %+v", report.Location, london)
	}
	if report.Current.Description != "Overcast" {
		t.Errorf("Description = %q, want %q", report.Current.Description, "Overcast")
	}
	if !report.Current.ObservedAt.Equal(observedAt) {
		t.Errorf("ObservedAt = %v, want %v", report.Current.ObservedAt, observedAt)
	}
}

func TestLookupRejectsInvalidLocations(t *testing.T) {
	testCases := map[string]string{
		"empty":                  "",
		"only whitespace":        "   ",
		"too long":               strings.Repeat("a", MaxLocationLength+1),
		"control character":      "Lon\x00don",
		"invalid UTF-8":          "Lon\xffdon",
		"right-to-left override": "Lon\u202Edon",
		"left-to-right mark":     "Lon\u200Edon",
		"bidi isolate":           "\u2066London\u2069",
		"zero-width space":       "Lon\u200Bdon",
		"byte order mark":        "\uFEFFLondon",
	}

	for name, rawLocation := range testCases {
		t.Run(name, func(t *testing.T) {
			geocoder := &fakeGeocoder{}
			_, err := NewService(geocoder, &fakeConditionsFetcher{}).
				Lookup(context.Background(), rawLocation)
			if !errors.Is(err, ErrInvalidLocation) {
				t.Errorf("Lookup(%q) error = %v, want ErrInvalidLocation", rawLocation, err)
			}
			if geocoder.receivedName != "" {
				t.Errorf("geocoder was called with %q for invalid input", geocoder.receivedName)
			}
		})
	}
}

func TestLookupAcceptsRealPlaceNameCharacters(t *testing.T) {
	// Apostrophes and hyphens are ordinary in place names, and Persian names use the
	// zero-width non-joiner, U+200C.
	for _, placeName := range []string{"O'Fallon", "Stratford-upon-Avon", "Zürich", "بندر\u200cعباس"} {
		geocoder := &fakeGeocoder{}
		_, err := NewService(geocoder, &fakeConditionsFetcher{}).Lookup(context.Background(), placeName)
		if err != nil || geocoder.receivedName != placeName {
			t.Errorf("Lookup(%q) error = %v, geocoder got %q; want it passed through",
				placeName, err, geocoder.receivedName)
		}
	}
}

func TestLookupAcceptsMaximumLengthMultibyteLocation(t *testing.T) {
	// 100 characters but 200 bytes: the limit counts characters, not bytes.
	maximumLengthLocation := strings.Repeat("ü", MaxLocationLength)
	_, err := NewService(&fakeGeocoder{}, &fakeConditionsFetcher{}).
		Lookup(context.Background(), maximumLengthLocation)
	if err != nil {
		t.Errorf("Lookup() error = %v, want nil", err)
	}
}

func TestLookupPropagatesGeocoderError(t *testing.T) {
	fetcher := &fakeConditionsFetcher{}
	geocoder := &fakeGeocoder{err: ErrLocationNotFound}

	_, err := NewService(geocoder, fetcher).Lookup(context.Background(), "Atlantis")
	if !errors.Is(err, ErrLocationNotFound) {
		t.Errorf("Lookup() error = %v, want ErrLocationNotFound", err)
	}
	if fetcher.called {
		t.Error("conditions were fetched after geocoding failed")
	}
}

func TestLookupPropagatesConditionsError(t *testing.T) {
	fetcher := &fakeConditionsFetcher{err: ErrUpstreamTimeout}

	_, err := NewService(&fakeGeocoder{}, fetcher).Lookup(context.Background(), "London")
	if !errors.Is(err, ErrUpstreamTimeout) {
		t.Errorf("Lookup() error = %v, want ErrUpstreamTimeout", err)
	}
}

func TestDescribeWeatherCode(t *testing.T) {
	descriptions := map[int]string{
		0: "Clear sky", 1: "Mainly clear", 2: "Partly cloudy", 3: "Overcast",
		45: "Fog", 48: "Depositing rime fog",
		51: "Light drizzle", 53: "Moderate drizzle", 55: "Dense drizzle",
		56: "Light freezing drizzle", 57: "Dense freezing drizzle",
		61: "Slight rain", 63: "Moderate rain", 65: "Heavy rain",
		66: "Light freezing rain", 67: "Heavy freezing rain",
		71: "Slight snowfall", 73: "Moderate snowfall", 75: "Heavy snowfall", 77: "Snow grains",
		80: "Slight rain showers", 81: "Moderate rain showers", 82: "Violent rain showers",
		85: "Slight snow showers", 86: "Heavy snow showers",
		95: "Thunderstorm", 96: "Thunderstorm with slight hail", 99: "Thunderstorm with heavy hail",
		4: "Unknown", -1: "Unknown",
	}

	for weatherCode, wantDescription := range descriptions {
		if got := DescribeWeatherCode(weatherCode); got != wantDescription {
			t.Errorf("DescribeWeatherCode(%d) = %q, want %q", weatherCode, got, wantDescription)
		}
	}
}

func TestLookupNormalizesToNFC(t *testing.T) {
	geocoder := &fakeGeocoder{}
	decomposed := "Zu\u0308rich" // "u" followed by a combining diaeresis
	if _, err := NewService(geocoder, &fakeConditionsFetcher{}).
		Lookup(context.Background(), decomposed); err != nil {
		t.Fatalf("Lookup() error = %v", err)
	}
	if geocoder.receivedName != "Z\u00fcrich" {
		t.Errorf("geocoder received %q, want the precomposed %q", geocoder.receivedName, "Zürich")
	}
}
