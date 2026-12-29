// Command stubupstream is a fake Open-Meteo used by the end-to-end tests. It answers the
// geocoding and forecast endpoints with canned data, and fails in known ways for specific
// place names so the tests can exercise the service's error handling without the real API.
//
// Place names and their behavior:
//
//	London       found; forecast succeeds
//	Brokenville  found; forecast returns 500
//	Slowtown     found; forecast answers after slowResponseDelay
//	Flakytown    found; every other forecast request returns 503, so retries succeed
//	Geobroken    geocoding returns 503
//	anything else  not found
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
)

// Stub behavior. Coordinates double as keys from geocoding to forecast behavior.
const (
	londonLatitude      = 51.50853
	londonLongitude     = -0.12574
	brokenvilleLatitude = 10
	slowtownLatitude    = 20
	flakytownLatitude   = 30
	fixedLongitude      = 0
	// slowResponseDelay must exceed the service's UPSTREAM_TIMEOUT in scripts/e2e.sh.
	slowResponseDelay = 3 * time.Second
	// observationUnixTime is a fixed observation time so assertions are deterministic.
	observationUnixTime = 1798583400

	readHeaderTimeout = 5 * time.Second
	shutdownTimeout   = 5 * time.Second
)

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	listenAddress := flag.String("address", "127.0.0.1:18081", "address to listen on")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	forecast := &forecastHandler{}
	router := http.NewServeMux()
	router.HandleFunc("GET /v1/search", handleSearch)
	router.Handle("GET /v1/forecast", forecast)

	server := &http.Server{
		Addr:              *listenAddress,
		Handler:           router,
		ReadHeaderTimeout: readHeaderTimeout,
	}
	go func() {
		<-ctx.Done()
		shutdownContext, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		_ = server.Shutdown(shutdownContext)
	}()

	_, _ = fmt.Printf("stub upstream listening on %s\n", *listenAddress)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func handleSearch(responseWriter http.ResponseWriter, request *http.Request) {
	responseWriter.Header().Set("Content-Type", "application/json")
	switch request.URL.Query().Get("name") {
	case "London":
		_, _ = fmt.Fprintf(responseWriter, `{"results":[{"name":"London","admin1":"England",`+
			`"country":"United Kingdom","latitude":%v,"longitude":%v,"timezone":"Europe/London"}]}`,
			londonLatitude, londonLongitude)
	case "Brokenville":
		writePlace(responseWriter, "Brokenville", brokenvilleLatitude)
	case "Slowtown":
		writePlace(responseWriter, "Slowtown", slowtownLatitude)
	case "Flakytown":
		writePlace(responseWriter, "Flakytown", flakytownLatitude)
	case "Geobroken":
		responseWriter.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprint(responseWriter, `{"error":true,"reason":"stub geocoding outage"}`)
	default:
		_, _ = fmt.Fprint(responseWriter, `{"generationtime_ms":0.05}`)
	}
}

func writePlace(responseWriter http.ResponseWriter, name string, latitude float64) {
	_, _ = fmt.Fprintf(responseWriter, `{"results":[{"name":%q,"country":"Stubland",`+
		`"latitude":%v,"longitude":%v,"timezone":"UTC"}]}`, name, latitude, fixedLongitude)
}

// forecastHandler serves the forecast endpoint. It counts Flakytown requests so it can fail
// every other one.
type forecastHandler struct {
	flakytownRequests atomic.Int64
}

func (handler *forecastHandler) ServeHTTP(
	responseWriter http.ResponseWriter, request *http.Request,
) {
	responseWriter.Header().Set("Content-Type", "application/json")
	switch request.URL.Query().Get("latitude") {
	case fmt.Sprint(flakytownLatitude):
		if handler.flakytownRequests.Add(1)%2 == 1 {
			responseWriter.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(responseWriter, `{"error":true,"reason":"stub transient outage"}`)
			return
		}
	case fmt.Sprint(brokenvilleLatitude):
		responseWriter.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(responseWriter, `{"error":true,"reason":"stub forecast outage"}`)
		return
	case fmt.Sprint(slowtownLatitude):
		select {
		case <-time.After(slowResponseDelay):
		case <-request.Context().Done():
			return
		}
	}
	// Like the real API, times are ISO 8601 strings unless Unix seconds are requested.
	observationTime := `"` + time.Unix(observationUnixTime, 0).UTC().Format("2006-01-02T15:04") + `"`
	if request.URL.Query().Get("timeformat") == "unixtime" {
		observationTime = fmt.Sprint(observationUnixTime)
	}
	_, _ = fmt.Fprintf(responseWriter, `{"current":{"time":%s,"temperature_2m":11.0,`+
		`"relative_humidity_2m":77,"apparent_temperature":7.3,"weather_code":3,`+
		`"wind_speed_10m":20.5,"wind_direction_10m":228}}`, observationTime)
}
