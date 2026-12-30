package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/config"
)

func TestExecuteWithoutArgumentsServes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	// Cancelled already, so the server starts and stops at once.
	cancel()
	err := Execute(ctx, nil, fakeEnvironment(map[string]string{
		config.EnvHTTPAddress: "127.0.0.1:0",
	}), &synchronizedBuffer{})
	if err != nil {
		t.Errorf("Execute() error = %v, want nil", err)
	}
}

func TestExecuteRejectsUnknownCommand(t *testing.T) {
	err := Execute(context.Background(), []string{"serve-forever"}, fakeEnvironment(nil),
		&synchronizedBuffer{})
	if err == nil || !strings.Contains(err.Error(), `unknown command "serve-forever"`) {
		t.Errorf("Execute() error = %v, want an unknown-command error", err)
	}
}

func TestExecuteHealthcheckProbesRunningService(t *testing.T) {
	service := startService(t, map[string]string{}, testDependencies(nil))
	address := strings.TrimPrefix(service.baseURL, "http://")

	err := Execute(context.Background(), []string{commandHealthcheck},
		fakeEnvironment(map[string]string{config.EnvHTTPAddress: address}), &synchronizedBuffer{})
	if err != nil {
		t.Errorf("healthcheck error = %v, want nil against a running service", err)
	}
	if err := service.stop(t); err != nil {
		t.Errorf("run() error = %v", err)
	}
}

func TestHealthcheckFailures(t *testing.T) {
	unhealthyServer := httptest.NewServer(http.HandlerFunc(
		func(responseWriter http.ResponseWriter, _ *http.Request) {
			responseWriter.WriteHeader(http.StatusServiceUnavailable)
		}))
	defer unhealthyServer.Close()
	closedListener := listenOnLoopback(t)
	closedAddress := closedListener.Addr().String()
	_ = closedListener.Close()

	testCases := []struct {
		name             string
		environment      map[string]string
		wantErrorContain string
	}{
		{
			name: "non-200 status",
			environment: map[string]string{
				config.EnvHTTPAddress: strings.TrimPrefix(unhealthyServer.URL, "http://"),
			},
			wantErrorContain: "status 503",
		},
		{
			name:             "nothing listening",
			environment:      map[string]string{config.EnvHTTPAddress: closedAddress},
			wantErrorContain: "liveness probe",
		},
		{
			name:             "address without port",
			environment:      map[string]string{config.EnvHTTPAddress: "localhost"},
			wantErrorContain: config.EnvHTTPAddress,
		},
		{
			name:             "invalid configuration",
			environment:      map[string]string{config.EnvShutdownTimeout: "never"},
			wantErrorContain: config.EnvShutdownTimeout,
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			err := Healthcheck(context.Background(), fakeEnvironment(testCase.environment),
				&http.Client{Timeout: time.Second})
			if err == nil || !strings.Contains(err.Error(), testCase.wantErrorContain) {
				t.Errorf("Healthcheck() error = %v, want it to contain %q",
					err, testCase.wantErrorContain)
			}
		})
	}
}

func TestHealthcheckRejectsUnbuildableRequest(t *testing.T) {
	// A nil context makes the request impossible to build.
	//nolint:staticcheck // SA1012: the nil context is the point of the test.
	err := Healthcheck(nil, fakeEnvironment(nil), &http.Client{})
	if err == nil || !strings.Contains(err.Error(), "build liveness request") {
		t.Errorf("Healthcheck() error = %v, want a request-building error", err)
	}
}

func TestLoopbackAddress(t *testing.T) {
	testCases := map[string]string{
		":8080":          "127.0.0.1:8080",
		"0.0.0.0:8080":   "127.0.0.1:8080",
		"[::]:8080":      "127.0.0.1:8080",
		"10.0.0.5:9090":  "10.0.0.5:9090",
		"localhost:8080": "localhost:8080",
	}
	for listenAddress, want := range testCases {
		got, err := loopbackAddress(listenAddress)
		if err != nil || got != want {
			t.Errorf("loopbackAddress(%q) = %q, %v; want %q", listenAddress, got, err, want)
		}
	}
}
