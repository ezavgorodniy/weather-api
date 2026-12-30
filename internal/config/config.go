// Package config loads service configuration from environment variables.
//
// Parsing, defaults, and type conversion are done by github.com/caarlos0/env from the struct
// tags on Config; this package adds the validation that tags cannot express, such as positive
// durations and timeouts that must nest inside each other.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"reflect"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/go-sql-driver/mysql"
)

// Environment variable names read by Load. Each must match an `env` tag on Config; a test
// checks that they do.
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

	EnvCacheMaxEntries   = "CACHE_MAX_ENTRIES"
	EnvCacheGeocodingTTL = "CACHE_GEOCODING_TTL"
	EnvCacheNotFoundTTL  = "CACHE_NOT_FOUND_TTL"
	EnvCacheForecastTTL  = "CACHE_FORECAST_TTL"

	// EnvMySQLDSN holds a password, so its value is never logged or echoed in errors.
	EnvMySQLDSN                = "MYSQL_DSN"
	EnvMySQLMaxOpenConnections = "MYSQL_MAX_OPEN_CONNECTIONS"
	EnvMySQLMigrate            = "MYSQL_MIGRATE"
	EnvLookupLogQueueSize      = "LOOKUP_LOG_QUEUE_SIZE"
	EnvLookupLogWriteTimeout   = "LOOKUP_LOG_WRITE_TIMEOUT"
)

// Limits on configuration values.
const (
	// maxUpstreamAttempts caps retries so a misconfiguration cannot multiply upstream load.
	maxUpstreamAttempts = 10
	// maxHealthCheckThreshold caps how long an outage can go unreported.
	maxHealthCheckThreshold = 10
	// maxCacheEntries caps the cache, which is held in memory.
	maxCacheEntries = 1_000_000
	// maxMySQLConnections caps the pool, so the service cannot exhaust the server's limit.
	maxMySQLConnections = 100
	// maxLookupLogQueueSize caps the entries held while the database is slow or down.
	maxLookupLogQueueSize = 100_000
	// upstreamCallsPerLookup is how many upstream calls one lookup makes in sequence
	// (geocoding, then forecast), so their combined budget must fit in the write timeout.
	upstreamCallsPerLookup = 2
)

// environmentTag is the struct tag naming each field's environment variable.
const environmentTag = "env"

// Environment is a set of environment variables, keyed by name. Tests pass their own;
// ProcessEnvironment returns the real one.
type Environment map[string]string

// ProcessEnvironment returns the environment of the running process.
func ProcessEnvironment() Environment {
	return env.ToMap(os.Environ())
}

// Config is the complete runtime configuration of the service. The tags name each field's
// environment variable and its default, which applies when the variable is unset or empty.
type Config struct {
	// HTTPAddress is the host:port the HTTP server listens on.
	HTTPAddress string `env:"HTTP_ADDRESS" envDefault:":8080"`
	// AdminHTTPAddress, when set, is a second listener that serves /metrics and the probes,
	// which the main listener then stops serving. Empty keeps everything on HTTPAddress.
	AdminHTTPAddress string `env:"ADMIN_HTTP_ADDRESS"`
	// HTTPReadHeaderTimeout bounds how long a client may take to send request headers,
	// which protects against slow-loris style connections.
	HTTPReadHeaderTimeout time.Duration `env:"HTTP_READ_HEADER_TIMEOUT" envDefault:"5s"`
	// HTTPReadTimeout bounds reading the whole request, including the body.
	HTTPReadTimeout time.Duration `env:"HTTP_READ_TIMEOUT" envDefault:"10s"`
	// HTTPWriteTimeout bounds the time from the end of the request headers to the end of the
	// response write.
	HTTPWriteTimeout time.Duration `env:"HTTP_WRITE_TIMEOUT" envDefault:"15s"`
	// HTTPIdleTimeout bounds how long a keep-alive connection may sit idle.
	HTTPIdleTimeout time.Duration `env:"HTTP_IDLE_TIMEOUT" envDefault:"60s"`
	// ShutdownTimeout bounds graceful shutdown before in-flight requests are abandoned.
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"10s"`
	// GeocodingURL is the Open-Meteo geocoding search endpoint.
	GeocodingURL string `env:"OPEN_METEO_GEOCODING_URL" envDefault:"https://geocoding-api.open-meteo.com/v1/search"` //nolint:lll // A tag cannot be split.
	// ForecastURL is the Open-Meteo forecast endpoint.
	ForecastURL string `env:"OPEN_METEO_FORECAST_URL" envDefault:"https://api.open-meteo.com/v1/forecast"` //nolint:lll // A tag cannot be split.
	// UpstreamTimeout bounds each call to an upstream API, including retries and reading the
	// body. A lookup makes two calls, so twice this must be shorter than HTTPWriteTimeout,
	// otherwise the client gets a dropped connection instead of a 504.
	UpstreamTimeout time.Duration `env:"UPSTREAM_TIMEOUT" envDefault:"5s"`
	// UpstreamAttemptTimeout bounds one try of an upstream call. It is at most UpstreamTimeout.
	UpstreamAttemptTimeout time.Duration `env:"UPSTREAM_ATTEMPT_TIMEOUT" envDefault:"2s"`
	// UpstreamMaxAttempts is the number of tries per upstream call, including the first.
	UpstreamMaxAttempts int `env:"UPSTREAM_MAX_ATTEMPTS" envDefault:"3"`
	// UpstreamRetryBaseDelay is the backoff before the first retry; it doubles each retry.
	UpstreamRetryBaseDelay time.Duration `env:"UPSTREAM_RETRY_BASE_DELAY" envDefault:"100ms"`
	// UpstreamRetryMaxDelay caps the backoff between retries.
	UpstreamRetryMaxDelay time.Duration `env:"UPSTREAM_RETRY_MAX_DELAY" envDefault:"1s"`
	// HealthCheckInterval is the time between dependency probe rounds. The default keeps
	// probing at about 2,900 calls a day across both Open-Meteo endpoints, well inside the
	// free tier's 10,000.
	HealthCheckInterval time.Duration `env:"HEALTH_CHECK_INTERVAL" envDefault:"60s"`
	// HealthCheckTimeout bounds each dependency probe. It is at most HealthCheckInterval.
	HealthCheckTimeout time.Duration `env:"HEALTH_CHECK_TIMEOUT" envDefault:"5s"`
	// HealthCheckThreshold is how many consecutive probe failures mark a dependency down.
	HealthCheckThreshold int `env:"HEALTH_CHECK_FAILURE_THRESHOLD" envDefault:"2"`
	// OTLPTracesEndpoint is where spans are exported. Empty disables trace export.
	OTLPTracesEndpoint string `env:"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"`
	// LogLevel is the minimum level logged: debug, info, warn, or error.
	LogLevel slog.Level `env:"LOG_LEVEL" envDefault:"info"`
	// CacheMaxEntries bounds how many geocoding results and forecasts are cached together.
	// Least-valuable entries are evicted first, so memory stays bounded however many
	// distinct locations are asked for.
	CacheMaxEntries int `env:"CACHE_MAX_ENTRIES" envDefault:"10000"`
	// CacheGeocodingTTL is how long a resolved place is cached. Coordinates of a place do
	// not change, so it is long.
	CacheGeocodingTTL time.Duration `env:"CACHE_GEOCODING_TTL" envDefault:"24h"`
	// CacheNotFoundTTL is how long "no such place" is cached. It is shorter than
	// CacheGeocodingTTL, so a place the provider adds becomes findable soon.
	CacheNotFoundTTL time.Duration `env:"CACHE_NOT_FOUND_TTL" envDefault:"1h"`
	// CacheForecastTTL is how long current conditions are cached. Open-Meteo updates them
	// every 15 minutes, so a shorter time to live serves data no more than one update old.
	CacheForecastTTL time.Duration `env:"CACHE_FORECAST_TTL" envDefault:"10m"`
	// MySQLDSN, when set, turns on logging every weather lookup response to MySQL, such as
	// weather:secret@tcp(localhost:13306)/weather. It must name a database.
	MySQLDSN string `env:"MYSQL_DSN"`
	// MySQL is MySQLDSN parsed, or nil when lookup logging is off.
	MySQL *mysql.Config `env:"-"`
	// MySQLMaxOpenConnections caps the connection pool.
	MySQLMaxOpenConnections int `env:"MYSQL_MAX_OPEN_CONNECTIONS" envDefault:"10"`
	// MySQLMigrate applies schema migrations at startup. Turn it off where migrations run as
	// a separate deployment step.
	MySQLMigrate bool `env:"MYSQL_MIGRATE" envDefault:"true"`
	// LookupLogQueueSize is how many responses can wait to be written; beyond it, new ones
	// are dropped rather than slowing requests.
	LookupLogQueueSize int `env:"LOOKUP_LOG_QUEUE_SIZE" envDefault:"1000"`
	// LookupLogWriteTimeout bounds each database write.
	LookupLogWriteTimeout time.Duration `env:"LOOKUP_LOG_WRITE_TIMEOUT" envDefault:"2s"`
}

// Load reads the configuration from environment, applying defaults for unset values, and
// validates it. Malformed values are reported together; range and ordering checks run once
// every value parses, because checking a half-parsed configuration would report errors for
// the fields that failed.
func Load(environment Environment) (Config, error) {
	// A nil map would make the parser read the process environment instead.
	if environment == nil {
		environment = Environment{}
	}

	loadedConfig, err := env.ParseAsWithOptions[Config](env.Options{Environment: environment})
	if err != nil {
		return Config{}, fmt.Errorf("invalid configuration: %w", nameVariables(err))
	}
	validationErrors := validate(loadedConfig)
	if loadedConfig.MySQLDSN != "" {
		mysqlConfig, err := parseMySQLDSN(loadedConfig.MySQLDSN)
		if err != nil {
			validationErrors = append(validationErrors, err)
		}
		loadedConfig.MySQL = mysqlConfig
	}
	if len(validationErrors) > 0 {
		return Config{}, fmt.Errorf("invalid configuration: %w", errors.Join(validationErrors...))
	}
	return loadedConfig, nil
}

// nameVariables rewrites the parser's errors, which name Go fields, to name the environment
// variables an operator has to fix.
func nameVariables(err error) error {
	var aggregateError env.AggregateError
	if !errors.As(err, &aggregateError) {
		return err
	}
	configType := reflect.TypeFor[Config]()
	renamedErrors := make([]error, 0, len(aggregateError.Errors))
	for _, fieldError := range aggregateError.Errors {
		var parseError env.ParseError
		if !errors.As(fieldError, &parseError) {
			renamedErrors = append(renamedErrors, fieldError)
			continue
		}
		field, _ := configType.FieldByName(parseError.Name)
		renamedErrors = append(renamedErrors,
			fmt.Errorf("%s: %w", field.Tag.Get(environmentTag), parseError.Err))
	}
	return errors.Join(renamedErrors...)
}

// validate returns every rule the parsed configuration breaks.
func validate(loadedConfig Config) []error {
	var validationErrors []error

	positiveDurations := []struct {
		environmentKey string
		value          time.Duration
	}{
		{environmentKey: EnvHTTPReadHeaderTimeout, value: loadedConfig.HTTPReadHeaderTimeout},
		{environmentKey: EnvHTTPReadTimeout, value: loadedConfig.HTTPReadTimeout},
		{environmentKey: EnvHTTPWriteTimeout, value: loadedConfig.HTTPWriteTimeout},
		{environmentKey: EnvHTTPIdleTimeout, value: loadedConfig.HTTPIdleTimeout},
		{environmentKey: EnvShutdownTimeout, value: loadedConfig.ShutdownTimeout},
		{environmentKey: EnvUpstreamTimeout, value: loadedConfig.UpstreamTimeout},
		{environmentKey: EnvUpstreamAttemptTimeout, value: loadedConfig.UpstreamAttemptTimeout},
		{environmentKey: EnvUpstreamRetryBaseDelay, value: loadedConfig.UpstreamRetryBaseDelay},
		{environmentKey: EnvUpstreamRetryMaxDelay, value: loadedConfig.UpstreamRetryMaxDelay},
		{environmentKey: EnvHealthCheckInterval, value: loadedConfig.HealthCheckInterval},
		{environmentKey: EnvHealthCheckTimeout, value: loadedConfig.HealthCheckTimeout},
		{environmentKey: EnvCacheGeocodingTTL, value: loadedConfig.CacheGeocodingTTL},
		{environmentKey: EnvCacheNotFoundTTL, value: loadedConfig.CacheNotFoundTTL},
		{environmentKey: EnvCacheForecastTTL, value: loadedConfig.CacheForecastTTL},
		{environmentKey: EnvLookupLogWriteTimeout, value: loadedConfig.LookupLogWriteTimeout},
	}
	for _, setting := range positiveDurations {
		// Every timeout in this service must actually bound something.
		if setting.value <= 0 {
			validationErrors = append(validationErrors,
				fmt.Errorf("%s: must be positive, got %s", setting.environmentKey, setting.value))
		}
	}

	boundedIntegers := []struct {
		environmentKey string
		value          int
		maximum        int
	}{
		{
			environmentKey: EnvUpstreamMaxAttempts,
			value:          loadedConfig.UpstreamMaxAttempts,
			maximum:        maxUpstreamAttempts,
		},
		{
			environmentKey: EnvHealthCheckThreshold,
			value:          loadedConfig.HealthCheckThreshold,
			maximum:        maxHealthCheckThreshold,
		},
		{
			environmentKey: EnvCacheMaxEntries,
			value:          loadedConfig.CacheMaxEntries,
			maximum:        maxCacheEntries,
		},
		{
			environmentKey: EnvMySQLMaxOpenConnections,
			value:          loadedConfig.MySQLMaxOpenConnections,
			maximum:        maxMySQLConnections,
		},
		{
			environmentKey: EnvLookupLogQueueSize,
			value:          loadedConfig.LookupLogQueueSize,
			maximum:        maxLookupLogQueueSize,
		},
	}
	for _, setting := range boundedIntegers {
		if setting.value < 1 || setting.value > setting.maximum {
			validationErrors = append(validationErrors, fmt.Errorf("%s: must be from 1 to %d, got %d",
				setting.environmentKey, setting.maximum, setting.value))
		}
	}

	urls := map[string]string{
		EnvGeocodingURL: loadedConfig.GeocodingURL,
		EnvForecastURL:  loadedConfig.ForecastURL,
	}
	if loadedConfig.OTLPTracesEndpoint != "" {
		urls[EnvOTLPTracesEndpoint] = loadedConfig.OTLPTracesEndpoint
	}
	for environmentKey, rawURL := range urls {
		if err := validateHTTPURL(rawURL); err != nil {
			validationErrors = append(validationErrors, fmt.Errorf("%s: %w", environmentKey, err))
		}
	}

	if sharesFixedAddress(loadedConfig.AdminHTTPAddress, loadedConfig.HTTPAddress) {
		validationErrors = append(validationErrors, fmt.Errorf("%s must differ from %s",
			EnvAdminHTTPAddress, EnvHTTPAddress))
	}

	if len(validationErrors) == 0 {
		validationErrors = append(validationErrors, validateTimeoutOrdering(loadedConfig)...)
	}
	return validationErrors
}

// parseMySQLDSN parses dsn. The error never includes the DSN, which holds a password.
func parseMySQLDSN(dsn string) (*mysql.Config, error) {
	mysqlConfig, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("%s: not a valid MySQL DSN", EnvMySQLDSN)
	}
	if mysqlConfig.DBName == "" {
		return nil, fmt.Errorf("%s: must name a database", EnvMySQLDSN)
	}
	return mysqlConfig, nil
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
