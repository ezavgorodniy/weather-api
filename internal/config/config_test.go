package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

// fakeEnvironment builds a LookupEnvFunc backed by a map.
func fakeEnvironment(values map[string]string) LookupEnvFunc {
	return func(key string) (string, bool) {
		value, found := values[key]
		return value, found
	}
}

func TestLoadAppliesDefaultsWhenEnvironmentIsEmpty(t *testing.T) {
	loadedConfig, err := Load(fakeEnvironment(nil))
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}

	want := Config{
		HTTPAddress:            DefaultHTTPAddress,
		HTTPReadHeaderTimeout:  DefaultHTTPReadHeaderTimeout,
		HTTPReadTimeout:        DefaultHTTPReadTimeout,
		HTTPWriteTimeout:       DefaultHTTPWriteTimeout,
		HTTPIdleTimeout:        DefaultHTTPIdleTimeout,
		ShutdownTimeout:        DefaultShutdownTimeout,
		GeocodingURL:           DefaultGeocodingURL,
		ForecastURL:            DefaultForecastURL,
		UpstreamTimeout:        DefaultUpstreamTimeout,
		LogLevel:               DefaultLogLevel,
		UpstreamAttemptTimeout: DefaultUpstreamAttemptTimeout,
		UpstreamMaxAttempts:    DefaultUpstreamMaxAttempts,
		UpstreamRetryBaseDelay: DefaultUpstreamRetryBaseDelay,
		UpstreamRetryMaxDelay:  DefaultUpstreamRetryMaxDelay,
		HealthCheckInterval:    DefaultHealthCheckInterval,
		HealthCheckTimeout:     DefaultHealthCheckTimeout,
		HealthCheckThreshold:   DefaultHealthCheckThreshold,
	}
	if loadedConfig != want {
		t.Errorf("Load() = %+v, want %+v", loadedConfig, want)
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
	if loadedConfig.HTTPAddress != DefaultHTTPAddress {
		t.Errorf("HTTPAddress = %q, want %q", loadedConfig.HTTPAddress, DefaultHTTPAddress)
	}
	if loadedConfig.ShutdownTimeout != DefaultShutdownTimeout {
		t.Errorf("ShutdownTimeout = %s, want %s", loadedConfig.ShutdownTimeout, DefaultShutdownTimeout)
	}
}

func TestLoadReadsEveryOverride(t *testing.T) {
	loadedConfig, err := Load(fakeEnvironment(map[string]string{
		EnvHTTPAddress:            "127.0.0.1:9090",
		EnvHTTPReadHeaderTimeout:  "1s",
		EnvHTTPReadTimeout:        "2s",
		EnvHTTPWriteTimeout:       "6s",
		EnvHTTPIdleTimeout:        "4s",
		EnvShutdownTimeout:        "500ms",
		EnvGeocodingURL:           "http://127.0.0.1:1/search",
		EnvForecastURL:            "https://forecast.example.com/v1/forecast",
		EnvUpstreamTimeout:        "2500ms",
		EnvOTLPTracesEndpoint:     "http://collector:4318/v1/traces",
		EnvLogLevel:               "debug",
		EnvUpstreamAttemptTimeout: "1s",
		EnvUpstreamMaxAttempts:    "5",
		EnvUpstreamRetryBaseDelay: "50ms",
		EnvUpstreamRetryMaxDelay:  "400ms",
		EnvHealthCheckInterval:    "30s",
		EnvHealthCheckTimeout:     "3s",
		EnvHealthCheckThreshold:   "4",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}

	want := Config{
		HTTPAddress:            "127.0.0.1:9090",
		HTTPReadHeaderTimeout:  time.Second,
		HTTPReadTimeout:        2 * time.Second,
		HTTPWriteTimeout:       6 * time.Second,
		HTTPIdleTimeout:        4 * time.Second,
		ShutdownTimeout:        500 * time.Millisecond,
		GeocodingURL:           "http://127.0.0.1:1/search",
		ForecastURL:            "https://forecast.example.com/v1/forecast",
		UpstreamTimeout:        2500 * time.Millisecond,
		OTLPTracesEndpoint:     "http://collector:4318/v1/traces",
		LogLevel:               slog.LevelDebug,
		UpstreamAttemptTimeout: time.Second,
		UpstreamMaxAttempts:    5,
		UpstreamRetryBaseDelay: 50 * time.Millisecond,
		UpstreamRetryMaxDelay:  400 * time.Millisecond,
		HealthCheckInterval:    30 * time.Second,
		HealthCheckTimeout:     3 * time.Second,
		HealthCheckThreshold:   4,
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

func TestLoadReportsAllInvalidValuesAtOnce(t *testing.T) {
	_, err := Load(fakeEnvironment(map[string]string{
		EnvHTTPReadTimeout:  "bad",
		EnvHTTPWriteTimeout: "-5s",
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
	for _, key := range []string{EnvUpstreamMaxAttempts, EnvHealthCheckThreshold} {
		for _, rawValue := range []string{"three", "0", "11"} {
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
