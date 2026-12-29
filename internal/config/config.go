// Package config loads service configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"time"
)

// Environment variable names read by Load.
//
//nolint:gosec // G101 false positive: these are variable names, not credentials.
const (
	EnvHTTPAddress           = "HTTP_ADDRESS"
	EnvHTTPReadHeaderTimeout = "HTTP_READ_HEADER_TIMEOUT"
	EnvHTTPReadTimeout       = "HTTP_READ_TIMEOUT"
	EnvHTTPWriteTimeout      = "HTTP_WRITE_TIMEOUT"
	EnvHTTPIdleTimeout       = "HTTP_IDLE_TIMEOUT"
	EnvShutdownTimeout       = "SHUTDOWN_TIMEOUT"
)

// Defaults applied when an environment variable is unset or empty.
const (
	DefaultHTTPAddress           = ":8080"
	DefaultHTTPReadHeaderTimeout = 5 * time.Second
	DefaultHTTPReadTimeout       = 10 * time.Second
	DefaultHTTPWriteTimeout      = 15 * time.Second
	DefaultHTTPIdleTimeout       = 60 * time.Second
	DefaultShutdownTimeout       = 10 * time.Second
)

// LookupEnvFunc matches os.LookupEnv so tests can supply a fake environment.
type LookupEnvFunc func(key string) (value string, found bool)

// Config is the complete runtime configuration of the service.
type Config struct {
	// HTTPAddress is the host:port the HTTP server listens on.
	HTTPAddress string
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
		HTTPAddress: stringOrDefault(lookupEnvironment, EnvHTTPAddress, DefaultHTTPAddress),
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
	}

	var validationErrors []error
	for _, setting := range durationSettings {
		parsedDuration, err := positiveDurationOrDefault(
			lookupEnvironment, setting.environmentKey, setting.defaultValue)
		if err != nil {
			validationErrors = append(validationErrors, err)
			continue
		}
		*setting.target = parsedDuration
	}

	if len(validationErrors) > 0 {
		return Config{}, fmt.Errorf("invalid configuration: %w", errors.Join(validationErrors...))
	}
	return loadedConfig, nil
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
