// Package config loads service configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"time"
)

// Environment variable names read by Load.
//
//nolint:gosec // G101 false positive: these are variable names, not credentials.
const (
	EnvHTTPAddress           = "HTTP_ADDRESS"
	EnvAdminHTTPAddress      = "ADMIN_HTTP_ADDRESS"
	EnvHTTPReadHeaderTimeout = "HTTP_READ_HEADER_TIMEOUT"
	EnvHTTPReadTimeout       = "HTTP_READ_TIMEOUT"
	EnvHTTPWriteTimeout      = "HTTP_WRITE_TIMEOUT"
	EnvHTTPIdleTimeout       = "HTTP_IDLE_TIMEOUT"
	EnvShutdownTimeout       = "SHUTDOWN_TIMEOUT"
	EnvGeocodingURL          = "OPEN_METEO_GEOCODING_URL"
	EnvForecastURL           = "OPEN_METEO_FORECAST_URL"
	EnvUpstreamTimeout       = "UPSTREAM_TIMEOUT"
	// EnvOTLPTracesEndpoint is the OpenTelemetry-standard variable for the OTLP/HTTP traces
	// URL, such as http://localhost:4318/v1/traces.
	EnvOTLPTracesEndpoint = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	EnvLogLevel           = "LOG_LEVEL"

	EnvUpstreamAttemptTimeout = "UPSTREAM_ATTEMPT_TIMEOUT"
	EnvUpstreamMaxAttempts    = "UPSTREAM_MAX_ATTEMPTS"
	EnvUpstreamRetryBaseDelay = "UPSTREAM_RETRY_BASE_DELAY"
	EnvUpstreamRetryMaxDelay  = "UPSTREAM_RETRY_MAX_DELAY"

	EnvHealthCheckInterval  = "HEALTH_CHECK_INTERVAL"
	EnvHealthCheckTimeout   = "HEALTH_CHECK_TIMEOUT"
	EnvHealthCheckThreshold = "HEALTH_CHECK_FAILURE_THRESHOLD"
)

// Defaults applied when an environment variable is unset or empty.
const (
	DefaultHTTPAddress           = ":8080"
	DefaultHTTPReadHeaderTimeout = 5 * time.Second
	DefaultHTTPReadTimeout       = 10 * time.Second
	DefaultHTTPWriteTimeout      = 15 * time.Second
	DefaultHTTPIdleTimeout       = 60 * time.Second
	DefaultShutdownTimeout       = 10 * time.Second
	DefaultGeocodingURL          = "https://geocoding-api.open-meteo.com/v1/search"
	DefaultForecastURL           = "https://api.open-meteo.com/v1/forecast"
	DefaultUpstreamTimeout       = 5 * time.Second
	DefaultLogLevel              = slog.LevelInfo

	DefaultUpstreamAttemptTimeout = 2 * time.Second
	DefaultUpstreamMaxAttempts    = 3
	DefaultUpstreamRetryBaseDelay = 100 * time.Millisecond
	DefaultUpstreamRetryMaxDelay  = time.Second

	// DefaultHealthCheckInterval keeps probing at about 2,900 calls a day across both
	// Open-Meteo endpoints, well inside the free tier's 10,000.
	DefaultHealthCheckInterval  = 60 * time.Second
	DefaultHealthCheckTimeout   = 5 * time.Second
	DefaultHealthCheckThreshold = 2
)

// Limits on configuration values.
const (
	// maxUpstreamAttempts caps retries so a misconfiguration cannot multiply upstream load.
	maxUpstreamAttempts = 10
	// maxHealthCheckThreshold caps how long an outage can go unreported.
	maxHealthCheckThreshold = 10
	// upstreamCallsPerLookup is how many upstream calls one lookup makes in sequence
	// (geocoding, then forecast), so their combined budget must fit in the write timeout.
	upstreamCallsPerLookup = 2
)

// LookupEnvFunc matches os.LookupEnv so tests can supply a fake environment.
type LookupEnvFunc func(key string) (value string, found bool)

// Config is the complete runtime configuration of the service.
type Config struct {
	// HTTPAddress is the host:port the HTTP server listens on.
	HTTPAddress string
	// AdminHTTPAddress, when set, is a second listener that serves /metrics and the probes,
	// which the main listener then stops serving. Empty keeps everything on HTTPAddress.
	AdminHTTPAddress string
	// HTTPReadHeaderTimeout bounds how long a client may take to send request headers,
	// which protects against slow-loris style connections.
	HTTPReadHeaderTimeout time.Duration
	// HTTPReadTimeout bounds reading the whole request, including the body.
	HTTPReadTimeout time.Duration
	// HTTPWriteTimeout bounds the time from the end of the request headers to the end of the
	// response write.
	HTTPWriteTimeout time.Duration
	// HTTPIdleTimeout bounds how long a keep-alive connection may sit idle.
	HTTPIdleTimeout time.Duration
	// ShutdownTimeout bounds graceful shutdown before in-flight requests are abandoned.
	ShutdownTimeout time.Duration
	// GeocodingURL is the Open-Meteo geocoding search endpoint.
	GeocodingURL string
	// ForecastURL is the Open-Meteo forecast endpoint.
	ForecastURL string
	// UpstreamTimeout bounds each call to an upstream API, including retries and reading the
	// body. A lookup makes two calls, so twice this must be shorter than HTTPWriteTimeout,
	// otherwise the client gets a dropped connection instead of a 504.
	UpstreamTimeout time.Duration
	// UpstreamAttemptTimeout bounds one try of an upstream call. It is at most UpstreamTimeout.
	UpstreamAttemptTimeout time.Duration
	// UpstreamMaxAttempts is the number of tries per upstream call, including the first.
	UpstreamMaxAttempts int
	// UpstreamRetryBaseDelay is the backoff before the first retry; it doubles each retry.
	UpstreamRetryBaseDelay time.Duration
	// UpstreamRetryMaxDelay caps the backoff between retries.
	UpstreamRetryMaxDelay time.Duration
	// HealthCheckInterval is the time between dependency probe rounds.
	HealthCheckInterval time.Duration
	// HealthCheckTimeout bounds each dependency probe. It is at most HealthCheckInterval.
	HealthCheckTimeout time.Duration
	// HealthCheckThreshold is how many consecutive probe failures mark a dependency down.
	HealthCheckThreshold int
	// OTLPTracesEndpoint is where spans are exported. Empty disables trace export.
	OTLPTracesEndpoint string
	// LogLevel is the minimum level logged: debug, info, warn, or error.
	LogLevel slog.Level
}

// durationSetting ties one environment variable to the Config field it populates.
type durationSetting struct {
	environmentKey string
	defaultValue   time.Duration
	target         *time.Duration
}

// Load reads the configuration through lookupEnvironment, applying defaults for unset values.
// It returns every invalid value in one joined error so an operator can fix them all at once.
func Load(lookupEnvironment LookupEnvFunc) (Config, error) {
	loadedConfig := Config{
		HTTPAddress:      stringOrDefault(lookupEnvironment, EnvHTTPAddress, DefaultHTTPAddress),
		AdminHTTPAddress: stringOrDefault(lookupEnvironment, EnvAdminHTTPAddress, ""),
	}

	var validationErrors []error
	if sharesFixedAddress(loadedConfig.AdminHTTPAddress, loadedConfig.HTTPAddress) {
		validationErrors = append(validationErrors, fmt.Errorf("%s must differ from %s",
			EnvAdminHTTPAddress, EnvHTTPAddress))
	}
	urlSettings := []struct {
		environmentKey string
		defaultValue   string
		target         *string
	}{
		{
			environmentKey: EnvGeocodingURL,
			defaultValue:   DefaultGeocodingURL,
			target:         &loadedConfig.GeocodingURL,
		},
		{
			environmentKey: EnvForecastURL,
			defaultValue:   DefaultForecastURL,
			target:         &loadedConfig.ForecastURL,
		},
	}
	for _, setting := range urlSettings {
		rawURL := stringOrDefault(lookupEnvironment, setting.environmentKey, setting.defaultValue)
		if err := validateHTTPURL(rawURL); err != nil {
			validationErrors = append(validationErrors,
				fmt.Errorf("%s: %w", setting.environmentKey, err))
			continue
		}
		*setting.target = rawURL
	}

	durationSettings := []durationSetting{
		{
			environmentKey: EnvHTTPReadHeaderTimeout,
			defaultValue:   DefaultHTTPReadHeaderTimeout,
			target:         &loadedConfig.HTTPReadHeaderTimeout,
		},
		{
			environmentKey: EnvHTTPReadTimeout,
			defaultValue:   DefaultHTTPReadTimeout,
			target:         &loadedConfig.HTTPReadTimeout,
		},
		{
			environmentKey: EnvHTTPWriteTimeout,
			defaultValue:   DefaultHTTPWriteTimeout,
			target:         &loadedConfig.HTTPWriteTimeout,
		},
		{
			environmentKey: EnvHTTPIdleTimeout,
			defaultValue:   DefaultHTTPIdleTimeout,
			target:         &loadedConfig.HTTPIdleTimeout,
		},
		{
			environmentKey: EnvShutdownTimeout,
			defaultValue:   DefaultShutdownTimeout,
			target:         &loadedConfig.ShutdownTimeout,
		},
		{
			environmentKey: EnvUpstreamTimeout,
			defaultValue:   DefaultUpstreamTimeout,
			target:         &loadedConfig.UpstreamTimeout,
		},
		{
			environmentKey: EnvUpstreamAttemptTimeout,
			defaultValue:   DefaultUpstreamAttemptTimeout,
			target:         &loadedConfig.UpstreamAttemptTimeout,
		},
		{
			environmentKey: EnvUpstreamRetryBaseDelay,
			defaultValue:   DefaultUpstreamRetryBaseDelay,
			target:         &loadedConfig.UpstreamRetryBaseDelay,
		},
		{
			environmentKey: EnvUpstreamRetryMaxDelay,
			defaultValue:   DefaultUpstreamRetryMaxDelay,
			target:         &loadedConfig.UpstreamRetryMaxDelay,
		},
		{
			environmentKey: EnvHealthCheckInterval,
			defaultValue:   DefaultHealthCheckInterval,
			target:         &loadedConfig.HealthCheckInterval,
		},
		{
			environmentKey: EnvHealthCheckTimeout,
			defaultValue:   DefaultHealthCheckTimeout,
			target:         &loadedConfig.HealthCheckTimeout,
		},
	}

	for _, setting := range durationSettings {
		parsedDuration, err := positiveDurationOrDefault(
			lookupEnvironment, setting.environmentKey, setting.defaultValue)
		if err != nil {
			validationErrors = append(validationErrors, err)
			continue
		}
		*setting.target = parsedDuration
	}

	loadedConfig.OTLPTracesEndpoint = stringOrDefault(lookupEnvironment, EnvOTLPTracesEndpoint, "")
	if loadedConfig.OTLPTracesEndpoint != "" {
		if err := validateHTTPURL(loadedConfig.OTLPTracesEndpoint); err != nil {
			validationErrors = append(validationErrors,
				fmt.Errorf("%s: %w", EnvOTLPTracesEndpoint, err))
		}
	}

	loadedConfig.LogLevel = DefaultLogLevel
	if rawLevel := stringOrDefault(lookupEnvironment, EnvLogLevel, ""); rawLevel != "" {
		if err := loadedConfig.LogLevel.UnmarshalText([]byte(rawLevel)); err != nil {
			validationErrors = append(validationErrors, fmt.Errorf("%s: %w", EnvLogLevel, err))
		}
	}

	integerSettings := []struct {
		environmentKey string
		defaultValue   int
		maximum        int
		target         *int
	}{
		{
			environmentKey: EnvUpstreamMaxAttempts,
			defaultValue:   DefaultUpstreamMaxAttempts,
			maximum:        maxUpstreamAttempts,
			target:         &loadedConfig.UpstreamMaxAttempts,
		},
		{
			environmentKey: EnvHealthCheckThreshold,
			defaultValue:   DefaultHealthCheckThreshold,
			maximum:        maxHealthCheckThreshold,
			target:         &loadedConfig.HealthCheckThreshold,
		},
	}
	for _, setting := range integerSettings {
		parsedValue, err := boundedIntegerOrDefault(lookupEnvironment,
			setting.environmentKey, setting.defaultValue, setting.maximum)
		if err != nil {
			validationErrors = append(validationErrors, err)
			continue
		}
		*setting.target = parsedValue
	}

	if len(validationErrors) == 0 {
		validationErrors = append(validationErrors, validateTimeoutOrdering(loadedConfig)...)
	}

	if len(validationErrors) > 0 {
		return Config{}, fmt.Errorf("invalid configuration: %w", errors.Join(validationErrors...))
	}
	return loadedConfig, nil
}

// sharesFixedAddress reports whether the admin listener would collide with the main one.
// Port 0 asks the system for any free port, so two such listeners never collide.
func sharesFixedAddress(adminAddress, mainAddress string) bool {
	if adminAddress != mainAddress {
		return false
	}
	_, port, err := net.SplitHostPort(adminAddress)
	return err != nil || port != "0"
}

// stringOrDefault returns the environment value for key, or defaultValue when unset or empty.
func stringOrDefault(lookupEnvironment LookupEnvFunc, key, defaultValue string) string {
	if value, found := lookupEnvironment(key); found && value != "" {
		return value
	}
	return defaultValue
}

// positiveDurationOrDefault parses the environment value for key as a Go duration such as
// "5s" or "250ms". Zero and negative durations are rejected because every timeout in this
// service must actually bound something.
func positiveDurationOrDefault(
	lookupEnvironment LookupEnvFunc, key string, defaultValue time.Duration,
) (time.Duration, error) {
	rawValue, found := lookupEnvironment(key)
	if !found || rawValue == "" {
		return defaultValue, nil
	}

	parsedDuration, err := time.ParseDuration(rawValue)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	if parsedDuration <= 0 {
		return 0, fmt.Errorf("%s: must be positive, got %s", key, parsedDuration)
	}
	return parsedDuration, nil
}

// validateHTTPURL accepts only absolute http or https URLs with a host.
func validateHTTPURL(rawURL string) error {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return fmt.Errorf("scheme must be http or https, got %q", parsedURL.Scheme)
	}
	if parsedURL.Host == "" {
		return errors.New("host must not be empty")
	}
	return nil
}

// boundedIntegerOrDefault parses the environment value for key as an integer from 1 to
// maximum, or returns defaultValue when unset or empty.
func boundedIntegerOrDefault(
	lookupEnvironment LookupEnvFunc, key string, defaultValue, maximum int,
) (int, error) {
	rawValue := stringOrDefault(lookupEnvironment, key, "")
	if rawValue == "" {
		return defaultValue, nil
	}
	parsedValue, err := strconv.Atoi(rawValue)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	if parsedValue < 1 || parsedValue > maximum {
		return 0, fmt.Errorf("%s: must be from 1 to %d, got %d", key, maximum, parsedValue)
	}
	return parsedValue, nil
}

// validateTimeoutOrdering checks that each budget fits inside the one that contains it.
func validateTimeoutOrdering(loadedConfig Config) []error {
	var orderingErrors []error
	if loadedConfig.UpstreamAttemptTimeout > loadedConfig.UpstreamTimeout {
		orderingErrors = append(orderingErrors, fmt.Errorf("%s (%s) must not exceed %s (%s)",
			EnvUpstreamAttemptTimeout, loadedConfig.UpstreamAttemptTimeout,
			EnvUpstreamTimeout, loadedConfig.UpstreamTimeout))
	}
	if upstreamCallsPerLookup*loadedConfig.UpstreamTimeout >= loadedConfig.HTTPWriteTimeout {
		orderingErrors = append(orderingErrors, fmt.Errorf(
			"%d x %s (%s) must be shorter than %s (%s)", upstreamCallsPerLookup,
			EnvUpstreamTimeout, loadedConfig.UpstreamTimeout,
			EnvHTTPWriteTimeout, loadedConfig.HTTPWriteTimeout))
	}
	if loadedConfig.HealthCheckTimeout > loadedConfig.HealthCheckInterval {
		orderingErrors = append(orderingErrors, fmt.Errorf("%s (%s) must not exceed %s (%s)",
			EnvHealthCheckTimeout, loadedConfig.HealthCheckTimeout,
			EnvHealthCheckInterval, loadedConfig.HealthCheckInterval))
	}
	return orderingErrors
}
