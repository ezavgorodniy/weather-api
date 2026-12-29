package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ezavgorodniy/weather-api/internal/config"
)

// testWaitTimeout bounds every wait in these tests so a regression fails instead of hanging.
const testWaitTimeout = 5 * time.Second

// synchronizedBuffer is a bytes.Buffer safe for the server goroutine to write while the test
// reads it.
type synchronizedBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (synchronized *synchronizedBuffer) Write(data []byte) (int, error) {
	synchronized.mutex.Lock()
	defer synchronized.mutex.Unlock()
	return synchronized.buffer.Write(data)
}

func (synchronized *synchronizedBuffer) String() string {
	synchronized.mutex.Lock()
	defer synchronized.mutex.Unlock()
	return synchronized.buffer.String()
}

func fakeEnvironment(values map[string]string) config.LookupEnvFunc {
	return func(key string) (string, bool) {
		value, found := values[key]
		return value, found
	}
}

func testConfig(shutdownTimeout time.Duration) config.Config {
	return config.Config{
		HTTPReadHeaderTimeout: time.Second,
		HTTPReadTimeout:       time.Second,
		HTTPWriteTimeout:      time.Second,
		HTTPIdleTimeout:       time.Second,
		ShutdownTimeout:       shutdownTimeout,
	}
}

func listenOnLoopback(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	return listener
}

// waitForListeningAddress polls output until Run reports its address, and returns it.
func waitForListeningAddress(t *testing.T, output *synchronizedBuffer) string {
	t.Helper()
	const listeningPrefix = "listening on "
	deadline := time.Now().Add(testWaitTimeout)
	for time.Now().Before(deadline) {
		if line, found := strings.CutPrefix(output.String(), listeningPrefix); found {
			return strings.TrimSpace(line)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server never reported its address; output = %q", output.String())
	return ""
}

func TestRunServesHealthAndShutsDownOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	output := &synchronizedBuffer{}
	runResult := make(chan error, 1)
	go func() {
		runResult <- Run(ctx, fakeEnvironment(map[string]string{
			config.EnvHTTPAddress: "127.0.0.1:0",
		}), output)
	}()

	address := waitForListeningAddress(t, output)
	response, err := http.Get("http://" + address + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Errorf("GET /health status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	cancel()
	select {
	case err := <-runResult:
		if err != nil {
			t.Errorf("Run() error = %v, want nil after cancel", err)
		}
	case <-time.After(testWaitTimeout):
		t.Fatal("Run did not return after cancel")
	}
}

func TestRunServesWeatherThroughOpenMeteo(t *testing.T) {
	fakeOpenMeteo := httptest.NewServer(http.HandlerFunc(
		func(responseWriter http.ResponseWriter, request *http.Request) {
			switch request.URL.Path {
			case "/search":
				_, _ = responseWriter.Write([]byte(`{"results":[{"name":"London",` +
					`"country":"United Kingdom","latitude":51.5,"longitude":-0.12}]}`))
			case "/forecast":
				_, _ = responseWriter.Write([]byte(`{"current":{"time":1798583400,` +
					`"temperature_2m":11.0,"weather_code":3}}`))
			default:
				http.NotFound(responseWriter, request)
			}
		}))
	defer fakeOpenMeteo.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	output := &synchronizedBuffer{}
	runResult := make(chan error, 1)
	go func() {
		runResult <- Run(ctx, fakeEnvironment(map[string]string{
			config.EnvHTTPAddress:  "127.0.0.1:0",
			config.EnvGeocodingURL: fakeOpenMeteo.URL + "/search",
			config.EnvForecastURL:  fakeOpenMeteo.URL + "/forecast",
		}), output)
	}()

	address := waitForListeningAddress(t, output)
	response, err := http.Get("http://" + address + "/weather/London")
	if err != nil {
		t.Fatalf("GET /weather/London: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	var body struct {
		Location struct {
			Name string `json:"name"`
		} `json:"location"`
		Current struct {
			TemperatureCelsius float64 `json:"temperature_celsius"`
			Description        string  `json:"description"`
		} `json:"current"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if response.StatusCode != http.StatusOK || body.Location.Name != "London" ||
		body.Current.TemperatureCelsius != 11 || body.Current.Description != "Overcast" {
		t.Errorf("status %d, body %+v; want 200 with London at 11°C, Overcast",
			response.StatusCode, body)
	}

	cancel()
	if err := <-runResult; err != nil {
		t.Errorf("Run() error = %v, want nil", err)
	}
}

func TestRunRejectsInvalidConfiguration(t *testing.T) {
	err := Run(context.Background(), fakeEnvironment(map[string]string{
		config.EnvShutdownTimeout: "never",
	}), &synchronizedBuffer{})
	if err == nil || !strings.Contains(err.Error(), config.EnvShutdownTimeout) {
		t.Errorf("Run() error = %v, want a configuration error naming %s",
			err, config.EnvShutdownTimeout)
	}
}

func TestRunReportsListenFailure(t *testing.T) {
	occupiedListener := listenOnLoopback(t)
	defer func() { _ = occupiedListener.Close() }()

	err := Run(context.Background(), fakeEnvironment(map[string]string{
		config.EnvHTTPAddress: occupiedListener.Addr().String(),
	}), &synchronizedBuffer{})
	if err == nil || !strings.Contains(err.Error(), "listen on") {
		t.Errorf("Run() error = %v, want a listen error", err)
	}
}

func TestServeReportsListenerFailure(t *testing.T) {
	closedListener := listenOnLoopback(t)
	_ = closedListener.Close()

	server := NewServer(testConfig(time.Second), http.NotFoundHandler())
	err := server.Serve(context.Background(), closedListener)
	if err == nil || !strings.Contains(err.Error(), "serve:") {
		t.Errorf("Serve() error = %v, want a serve error", err)
	}
}

func TestServeReportsShutdownTimeoutWhenRequestOutlivesIt(t *testing.T) {
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	defer close(releaseRequest)

	blockingHandler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(requestStarted)
		<-releaseRequest
	})

	listener := listenOnLoopback(t)
	server := NewServer(testConfig(10*time.Millisecond), blockingHandler)

	ctx, cancel := context.WithCancel(context.Background())
	serveResult := make(chan error, 1)
	go func() { serveResult <- server.Serve(ctx, listener) }()

	go func() {
		response, err := http.Get("http://" + listener.Addr().String() + "/")
		if err == nil {
			_ = response.Body.Close()
		}
	}()

	select {
	case <-requestStarted:
	case <-time.After(testWaitTimeout):
		t.Fatal("request never reached the handler")
	}
	cancel()

	select {
	case err := <-serveResult:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Serve() error = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(testWaitTimeout):
		t.Fatal("Serve did not return after cancel")
	}
}
