package config

import (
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
		HTTPAddress:           DefaultHTTPAddress,
		HTTPReadHeaderTimeout: DefaultHTTPReadHeaderTimeout,
		HTTPReadTimeout:       DefaultHTTPReadTimeout,
		HTTPWriteTimeout:      DefaultHTTPWriteTimeout,
		HTTPIdleTimeout:       DefaultHTTPIdleTimeout,
		ShutdownTimeout:       DefaultShutdownTimeout,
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
		EnvHTTPAddress:           "127.0.0.1:9090",
		EnvHTTPReadHeaderTimeout: "1s",
		EnvHTTPReadTimeout:       "2s",
		EnvHTTPWriteTimeout:      "3s",
		EnvHTTPIdleTimeout:       "4s",
		EnvShutdownTimeout:       "500ms",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}

	want := Config{
		HTTPAddress:           "127.0.0.1:9090",
		HTTPReadHeaderTimeout: time.Second,
		HTTPReadTimeout:       2 * time.Second,
		HTTPWriteTimeout:      3 * time.Second,
		HTTPIdleTimeout:       4 * time.Second,
		ShutdownTimeout:       500 * time.Millisecond,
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
