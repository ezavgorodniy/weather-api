package config

import (
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caarlos0/env/v11"
)

// fakeEnvironment builds an Environment from values.
func fakeEnvironment(values map[string]string) Environment {
	return Environment(values)
}

func TestLoadAppliesDefaultsWhenEnvironmentIsEmpty(t *testing.T) {
	loadedConfig, err := Load(fakeEnvironment(nil))
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}

	if loadedConfig != defaultConfig() {
		t.Errorf("Load() = %+v, want %+v", loadedConfig, defaultConfig())
	}
}

// defaultConfig is the configuration with nothing set, as documented in the README.
func defaultConfig() Config {
	return Config{
		HTTPAddress:             ":8080",
		HTTPReadHeaderTimeout:   5 * time.Second,
		HTTPReadTimeout:         10 * time.Second,
		HTTPWriteTimeout:        15 * time.Second,
		HTTPIdleTimeout:         60 * time.Second,
		ShutdownTimeout:         10 * time.Second,
		GeocodingURL:            "https://geocoding-api.open-meteo.com/v1/search",
		ForecastURL:             "https://api.open-meteo.com/v1/forecast",
		UpstreamTimeout:         5 * time.Second,
		LogLevel:                slog.LevelInfo,
		UpstreamAttemptTimeout:  2 * time.Second,
		UpstreamMaxAttempts:     3,
		UpstreamRetryBaseDelay:  100 * time.Millisecond,
		UpstreamRetryMaxDelay:   time.Second,
		HealthCheckInterval:     60 * time.Second,
		HealthCheckTimeout:      5 * time.Second,
		HealthCheckThreshold:    2,
		CacheMaxEntries:         10000,
		CacheGeocodingTTL:       24 * time.Hour,
		CacheNotFoundTTL:        time.Hour,
		CacheForecastTTL:        10 * time.Minute,
		MySQLMaxOpenConnections: 10,
		MySQLMigrate:            true,
		LookupLogQueueSize:      1000,
		LookupLogWriteTimeout:   2 * time.Second,
	}
}

func TestLoadTreatsEmptyValuesAsUnset(t *testing.T) {
	loadedConfig, err := Load(fakeEnvironment(map[string]string{
		EnvHTTPAddress:     "",
		EnvShutdownTimeout: "",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if loadedConfig != defaultConfig() {
		t.Errorf("Load() = %+v, want the defaults %+v", loadedConfig, defaultConfig())
	}
}

func TestLoadReadsEveryOverride(t *testing.T) {
	loadedConfig, err := Load(fakeEnvironment(map[string]string{
		EnvHTTPAddress:             "127.0.0.1:9090",
		EnvHTTPReadHeaderTimeout:   "1s",
		EnvHTTPReadTimeout:         "2s",
		EnvHTTPWriteTimeout:        "6s",
		EnvHTTPIdleTimeout:         "4s",
		EnvShutdownTimeout:         "500ms",
		EnvGeocodingURL:            "http://127.0.0.1:1/search",
		EnvForecastURL:             "https://forecast.example.com/v1/forecast",
		EnvUpstreamTimeout:         "2500ms",
		EnvOTLPTracesEndpoint:      "http://collector:4318/v1/traces",
		EnvLogLevel:                "debug",
		EnvUpstreamAttemptTimeout:  "1s",
		EnvUpstreamMaxAttempts:     "5",
		EnvUpstreamRetryBaseDelay:  "50ms",
		EnvUpstreamRetryMaxDelay:   "400ms",
		EnvHealthCheckInterval:     "30s",
		EnvHealthCheckTimeout:      "3s",
		EnvHealthCheckThreshold:    "4",
		EnvCacheMaxEntries:         "500",
		EnvCacheGeocodingTTL:       "1h",
		EnvCacheNotFoundTTL:        "5m",
		EnvCacheForecastTTL:        "2m",
		EnvMySQLMaxOpenConnections: "5",
		EnvMySQLMigrate:            "false",
		EnvLookupLogQueueSize:      "50",
		EnvLookupLogWriteTimeout:   "500ms",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}

	want := Config{
		HTTPAddress:             "127.0.0.1:9090",
		HTTPReadHeaderTimeout:   time.Second,
		HTTPReadTimeout:         2 * time.Second,
		HTTPWriteTimeout:        6 * time.Second,
		HTTPIdleTimeout:         4 * time.Second,
		ShutdownTimeout:         500 * time.Millisecond,
		GeocodingURL:            "http://127.0.0.1:1/search",
		ForecastURL:             "https://forecast.example.com/v1/forecast",
		UpstreamTimeout:         2500 * time.Millisecond,
		OTLPTracesEndpoint:      "http://collector:4318/v1/traces",
		LogLevel:                slog.LevelDebug,
		UpstreamAttemptTimeout:  time.Second,
		UpstreamMaxAttempts:     5,
		UpstreamRetryBaseDelay:  50 * time.Millisecond,
		UpstreamRetryMaxDelay:   400 * time.Millisecond,
		HealthCheckInterval:     30 * time.Second,
		HealthCheckTimeout:      3 * time.Second,
		HealthCheckThreshold:    4,
		CacheMaxEntries:         500,
		CacheGeocodingTTL:       time.Hour,
		CacheNotFoundTTL:        5 * time.Minute,
		CacheForecastTTL:        2 * time.Minute,
		MySQLMaxOpenConnections: 5,
		LookupLogQueueSize:      50,
		LookupLogWriteTimeout:   500 * time.Millisecond,
	}
	if loadedConfig != want {
		t.Errorf("Load() = %+v, want %+v", loadedConfig, want)
	}
}

func TestLoadRejectsInvalidDurations(t *testing.T) {
	testCases := []struct {
		name             string
		rawValue         string
		wantErrorContain string
	}{
		{name: "unparsable", rawValue: "soon", wantErrorContain: "invalid duration"},
		{name: "zero", rawValue: "0s", wantErrorContain: "must be positive"},
		{name: "negative", rawValue: "-1s", wantErrorContain: "must be positive"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := Load(fakeEnvironment(map[string]string{EnvHTTPReadTimeout: testCase.rawValue}))
			if err == nil {
				t.Fatal("Load() error = nil, want an error")
			}
			if !strings.Contains(err.Error(), EnvHTTPReadTimeout) {
				t.Errorf("error %q does not name %s", err, EnvHTTPReadTimeout)
			}
			if !strings.Contains(err.Error(), testCase.wantErrorContain) {
				t.Errorf("error %q does not contain %q", err, testCase.wantErrorContain)
			}
		})
	}
}

func TestLoadReportsAllMalformedValuesAtOnce(t *testing.T) {
	_, err := Load(fakeEnvironment(map[string]string{
		EnvHTTPReadTimeout:  "bad",
		EnvHTTPWriteTimeout: "worse",
	}))
	if err == nil {
		t.Fatal("Load() error = nil, want an error")
	}
	for _, key := range []string{EnvHTTPReadTimeout, EnvHTTPWriteTimeout} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error %q does not name %s", err, key)
		}
	}
}

func TestLoadRejectsInvalidURLs(t *testing.T) {
	testCases := []struct {
		name             string
		rawURL           string
		wantErrorContain string
	}{
		{name: "unparsable", rawURL: "http://[::1", wantErrorContain: "missing ']'"},
		{name: "wrong scheme", rawURL: "ftp://example.com", wantErrorContain: "scheme"},
		{name: "relative", rawURL: "/v1/search", wantErrorContain: "scheme"},
		{name: "no host", rawURL: "http:///v1/search", wantErrorContain: "host"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := Load(fakeEnvironment(map[string]string{EnvForecastURL: testCase.rawURL}))
			if err == nil {
				t.Fatal("Load() error = nil, want an error")
			}
			if !strings.Contains(err.Error(), EnvForecastURL) ||
				!strings.Contains(err.Error(), testCase.wantErrorContain) {
				t.Errorf("error %q, want it to name %s and contain %q",
					err, EnvForecastURL, testCase.wantErrorContain)
			}
		})
	}
}

func TestLoadRequiresBudgetsToNest(t *testing.T) {
	testCases := []struct {
		name             string
		environment      map[string]string
		wantErrorContain string
	}{
		{
			name: "two upstream calls exceed the write timeout",
			environment: map[string]string{
				EnvUpstreamTimeout:  "8s",
				EnvHTTPWriteTimeout: "15s",
			},
			wantErrorContain: "2 x UPSTREAM_TIMEOUT",
		},
		{
			name: "attempt longer than the whole call",
			environment: map[string]string{
				EnvUpstreamAttemptTimeout: "6s",
				EnvUpstreamTimeout:        "5s",
			},
			wantErrorContain: "UPSTREAM_ATTEMPT_TIMEOUT (6s) must not exceed",
		},
		{
			name: "health probe longer than its interval",
			environment: map[string]string{
				EnvHealthCheckTimeout:  "10s",
				EnvHealthCheckInterval: "5s",
			},
			wantErrorContain: "HEALTH_CHECK_TIMEOUT (10s) must not exceed",
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := Load(fakeEnvironment(testCase.environment))
			if err == nil || !strings.Contains(err.Error(), testCase.wantErrorContain) {
				t.Errorf("Load() error = %v, want it to contain %q", err, testCase.wantErrorContain)
			}
		})
	}
}

func TestLoadRejectsInvalidIntegers(t *testing.T) {
	// Each setting with a value just above its own maximum.
	aboveMaximum := map[string]string{
		EnvUpstreamMaxAttempts:     "11",
		EnvHealthCheckThreshold:    "11",
		EnvCacheMaxEntries:         "1000001",
		EnvMySQLMaxOpenConnections: "101",
		EnvLookupLogQueueSize:      "100001",
	}
	for key, tooLarge := range aboveMaximum {
		for _, rawValue := range []string{"three", "0", tooLarge} {
			_, err := Load(fakeEnvironment(map[string]string{key: rawValue}))
			if err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("Load(%s=%q) error = %v, want an error naming %s", key, rawValue, err, key)
			}
		}
	}
}

func TestLoadRejectsInvalidOTLPEndpoint(t *testing.T) {
	_, err := Load(fakeEnvironment(map[string]string{EnvOTLPTracesEndpoint: "collector:4318"}))
	if err == nil || !strings.Contains(err.Error(), EnvOTLPTracesEndpoint) {
		t.Errorf("Load() error = %v, want an error naming %s", err, EnvOTLPTracesEndpoint)
	}
}

func TestLoadRejectsInvalidLogLevel(t *testing.T) {
	_, err := Load(fakeEnvironment(map[string]string{EnvLogLevel: "loud"}))
	if err == nil || !strings.Contains(err.Error(), EnvLogLevel) {
		t.Errorf("Load() error = %v, want an error naming %s", err, EnvLogLevel)
	}
}

func TestLoadRejectsAdminAddressEqualToMainAddress(t *testing.T) {
	_, err := Load(fakeEnvironment(map[string]string{
		EnvHTTPAddress:      ":8080",
		EnvAdminHTTPAddress: ":8080",
	}))
	if err == nil || !strings.Contains(err.Error(), EnvAdminHTTPAddress) {
		t.Errorf("Load() error = %v, want an error naming %s", err, EnvAdminHTTPAddress)
	}
}

func TestLoadAllowsTwoListenersOnAnyFreePort(t *testing.T) {
	_, err := Load(fakeEnvironment(map[string]string{
		EnvHTTPAddress:      "127.0.0.1:0",
		EnvAdminHTTPAddress: "127.0.0.1:0",
	}))
	if err != nil {
		t.Errorf("Load() error = %v, want port 0 allowed for both", err)
	}
}

func TestLoadRejectsEqualUnparsableAddresses(t *testing.T) {
	_, err := Load(fakeEnvironment(map[string]string{
		EnvHTTPAddress:      "nonsense",
		EnvAdminHTTPAddress: "nonsense",
	}))
	if err == nil || !strings.Contains(err.Error(), EnvAdminHTTPAddress) {
		t.Errorf("Load() error = %v, want an error naming %s", err, EnvAdminHTTPAddress)
	}
}

func TestEnvironmentConstantsMatchTags(t *testing.T) {
	constants := []string{
		EnvHTTPAddress, EnvAdminHTTPAddress, EnvHTTPReadHeaderTimeout, EnvHTTPReadTimeout,
		EnvHTTPWriteTimeout, EnvHTTPIdleTimeout, EnvShutdownTimeout, EnvGeocodingURL,
		EnvForecastURL, EnvUpstreamTimeout, EnvOTLPTracesEndpoint, EnvLogLevel,
		EnvUpstreamAttemptTimeout, EnvUpstreamMaxAttempts, EnvUpstreamRetryBaseDelay,
		EnvUpstreamRetryMaxDelay, EnvHealthCheckInterval, EnvHealthCheckTimeout,
		EnvHealthCheckThreshold, EnvCacheMaxEntries, EnvCacheGeocodingTTL, EnvCacheNotFoundTTL,
		EnvCacheForecastTTL, EnvMySQLDSN, EnvMySQLMaxOpenConnections, EnvMySQLMigrate,
		EnvLookupLogQueueSize, EnvLookupLogWriteTimeout,
	}
	tags := make(map[string]bool)
	for field := range reflect.TypeFor[Config]().Fields() {
		// "-" marks a field derived from another, such as the parsed DSN.
		if tag := field.Tag.Get(environmentTag); tag != "-" {
			tags[tag] = true
		}
	}
	for _, constant := range constants {
		if !tags[constant] {
			t.Errorf("constant %s matches no env tag on Config", constant)
		}
	}
	if len(tags) != len(constants) {
		t.Errorf("Config has %d env tags but there are %d constants", len(tags), len(constants))
	}
}

func TestLoadIgnoresProcessEnvironmentWhenGivenNone(t *testing.T) {
	t.Setenv(EnvHTTPAddress, ":1234")
	loadedConfig, err := Load(nil)
	if err != nil || loadedConfig.HTTPAddress != ":8080" {
		t.Errorf("Load(nil) = %q, %v; want the default, not the process environment",
			loadedConfig.HTTPAddress, err)
	}
}

func TestProcessEnvironmentReadsTheProcess(t *testing.T) {
	t.Setenv(EnvHTTPAddress, ":1234")
	if address := ProcessEnvironment()[EnvHTTPAddress]; address != ":1234" {
		t.Errorf("ProcessEnvironment()[%s] = %q, want :1234", EnvHTTPAddress, address)
	}
}

func TestNameVariablesKeepsErrorsItCannotRename(t *testing.T) {
	plainError := errors.New("not from the parser")
	if err := nameVariables(plainError); !errors.Is(err, plainError) {
		t.Errorf("nameVariables(plain) = %v, want it unchanged", err)
	}
	otherFieldError := errors.New("another kind of field error")
	err := nameVariables(env.AggregateError{Errors: []error{otherFieldError}})
	if !errors.Is(err, otherFieldError) {
		t.Errorf("nameVariables(aggregate) = %v, want the field error kept", err)
	}
}

func TestLoadParsesMySQLDSN(t *testing.T) {
	loadedConfig, err := Load(fakeEnvironment(map[string]string{
		EnvMySQLDSN: "weather:secret@tcp(db.internal:3306)/weather",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loadedConfig.MySQL == nil || loadedConfig.MySQL.Addr != "db.internal:3306" ||
		loadedConfig.MySQL.DBName != "weather" || loadedConfig.MySQL.Passwd != "secret" {
		t.Errorf("MySQL = %+v, want the parsed DSN", loadedConfig.MySQL)
	}
}

func TestLoadLeavesMySQLOffWithoutDSN(t *testing.T) {
	loadedConfig, err := Load(fakeEnvironment(nil))
	if err != nil || loadedConfig.MySQL != nil {
		t.Errorf("MySQL = %+v, %v; want nil when MYSQL_DSN is unset", loadedConfig.MySQL, err)
	}
}

func TestLoadRejectsBadMySQLDSNWithoutEchoingIt(t *testing.T) {
	testCases := map[string]string{
		"weather:s3cr3t-password@tcp(db:3306)/":           "must name a database",
		"weather:s3cr3t-password@tcp(db:3306/weather?x=%": "not a valid MySQL DSN",
	}
	for dsn, wantErrorContain := range testCases {
		_, err := Load(fakeEnvironment(map[string]string{EnvMySQLDSN: dsn}))
		if err == nil || !strings.Contains(err.Error(), wantErrorContain) {
			t.Errorf("Load(%s) error = %v, want %q", EnvMySQLDSN, err, wantErrorContain)
			continue
		}
		if strings.Contains(err.Error(), "s3cr3t-password") {
			t.Errorf("error %q echoes the DSN's password", err)
		}
	}
}
