package lookuplog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-sql-driver/mysql"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/ezavgorodniy/weather-api/internal/lookuplog/sqlcdb"
)

// testWaitTimeout bounds every wait so a regression fails instead of hanging.
const testWaitTimeout = 5 * time.Second

// recordingStore keeps inserted entries, or fails with err.
type recordingStore struct {
	mutex   sync.Mutex
	entries []Entry
	// spanContexts are the spans the write contexts carried, one per Insert.
	spanContexts []trace.SpanContext
	err          error
	// block, when set, holds every Insert until it is closed.
	block chan struct{}
}

func (store *recordingStore) Insert(ctx context.Context, entry Entry) error {
	if store.block != nil {
		<-store.block
	}
	store.mutex.Lock()
	defer store.mutex.Unlock()
	store.spanContexts = append(store.spanContexts, trace.SpanContextFromContext(ctx))
	if store.err != nil {
		return store.err
	}
	store.entries = append(store.entries, entry)
	return nil
}

func (store *recordingStore) stored() []Entry {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	return append([]Entry(nil), store.entries...)
}

// resultLog records Recorder calls.
type resultLog struct {
	mutex   sync.Mutex
	results map[string]int
}

func (log *resultLog) record(_ context.Context, result string) {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	if log.results == nil {
		log.results = make(map[string]int)
	}
	log.results[result]++
}

func (log *resultLog) count(result string) int {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	return log.results[result]
}

// captureQueue keeps enqueued entries.
type captureQueue struct {
	entries []Entry
}

func (queue *captureQueue) Enqueue(_ context.Context, entry Entry) {
	queue.entries = append(queue.entries, entry)
}

func fixedRequestID(ctx context.Context) (string, bool) {
	requestID, found := ctx.Value(requestIDKey{}).(string)
	return requestID, found
}

type requestIDKey struct{}

const testRoute = "GET /weather/{location}"

func testRouter(body string, statusCode int) *http.ServeMux {
	router := http.NewServeMux()
	router.HandleFunc(testRoute, func(responseWriter http.ResponseWriter, _ *http.Request) {
		responseWriter.Header().Set("Content-Type", "application/json")
		responseWriter.WriteHeader(statusCode)
		_, _ = responseWriter.Write([]byte(body))
	})
	router.HandleFunc("GET /livez", func(responseWriter http.ResponseWriter, _ *http.Request) {
		_, _ = responseWriter.Write([]byte(`{"status":"ok"}`))
	})
	return router
}

func TestMiddlewareRecordsWeatherResponses(t *testing.T) {
	queue := &captureQueue{}
	handler := Middleware(queue, testRoute, "location", fixedRequestID)(
		testRouter(`{"error":{"code":"location_not_found"}}`, http.StatusNotFound))

	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithSpanContext(
		context.WithValue(context.Background(), requestIDKey{}, "request-1"),
		trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID}))
	request := httptest.NewRequest(http.MethodGet, "/weather/S%C3%A3o%20Paulo", nil).
		WithContext(ctx)
	responseRecorder := httptest.NewRecorder()
	handler.ServeHTTP(responseRecorder, request)

	if responseRecorder.Code != http.StatusNotFound ||
		!strings.Contains(responseRecorder.Body.String(), "location_not_found") {
		t.Errorf("response = %d %q, want the handler's response passed through",
			responseRecorder.Code, responseRecorder.Body)
	}
	if len(queue.entries) != 1 {
		t.Fatalf("enqueued %d entries, want 1", len(queue.entries))
	}
	entry := queue.entries[0]
	if entry.LocationQuery != "São Paulo" || entry.StatusCode != http.StatusNotFound ||
		entry.RequestID != "request-1" || entry.TraceID != traceID.String() ||
		string(entry.ResponseBody) != `{"error":{"code":"location_not_found"}}` ||
		entry.RequestedAt.Location() != time.UTC || entry.Duration <= 0 ||
		entry.SpanContext.SpanID() != spanID {
		t.Errorf("entry = %+v, want every field from the request and response", entry)
	}
}

func TestMiddlewareIgnoresOtherRoutes(t *testing.T) {
	queue := &captureQueue{}
	handler := Middleware(queue, testRoute, "location", fixedRequestID)(testRouter("{}", 200))

	for _, target := range []string{"/livez", "/unknown"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
	}
	if len(queue.entries) != 0 {
		t.Errorf("enqueued %d entries for other routes, want none", len(queue.entries))
	}
}

func TestMiddlewareCapturesImplicitStatusAndBoundsTheBody(t *testing.T) {
	queue := &captureQueue{}
	router := http.NewServeMux()
	router.HandleFunc(testRoute, func(responseWriter http.ResponseWriter, _ *http.Request) {
		chunk := []byte(strings.Repeat("a", maxResponseBodyBytes))
		_, _ = responseWriter.Write(chunk)
		_, _ = responseWriter.Write(chunk)
	})
	handler := Middleware(queue, testRoute, "location", fixedRequestID)(router)

	responseRecorder := httptest.NewRecorder()
	handler.ServeHTTP(responseRecorder, httptest.NewRequest(http.MethodGet, "/weather/x", nil))

	entry := queue.entries[0]
	if entry.StatusCode != http.StatusOK || entry.TraceID != "" || entry.RequestID != "" {
		t.Errorf("entry = %d %q %q, want 200 with no trace or request ID",
			entry.StatusCode, entry.TraceID, entry.RequestID)
	}
	if len(entry.ResponseBody) != maxResponseBodyBytes+1 {
		t.Errorf("captured %d bytes, want %d", len(entry.ResponseBody), maxResponseBodyBytes+1)
	}
	if responseRecorder.Body.Len() != 2*maxResponseBodyBytes {
		t.Errorf("client got %d bytes, want the whole body", responseRecorder.Body.Len())
	}
}

func TestMiddlewareRecordsEmptyResponseAsOK(t *testing.T) {
	queue := &captureQueue{}
	router := http.NewServeMux()
	router.HandleFunc(testRoute, func(http.ResponseWriter, *http.Request) {})
	Middleware(queue, testRoute, "location", fixedRequestID)(router).ServeHTTP(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/weather/x", nil))

	if queue.entries[0].StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", queue.entries[0].StatusCode)
	}
}

func TestResponseCaptureUnwraps(t *testing.T) {
	underlying := httptest.NewRecorder()
	capture := &responseCapture{ResponseWriter: underlying}
	capture.WriteHeader(http.StatusTeapot)
	capture.WriteHeader(http.StatusOK)
	if capture.Unwrap() != underlying || capture.statusCode() != http.StatusTeapot {
		t.Errorf("Unwrap or status wrong: status %d", capture.statusCode())
	}
}

func TestBoundedMakesEveryValueStorable(t *testing.T) {
	entry := Entry{
		LocationQuery: strings.Repeat("ü", maxLocationQueryCharacters+5) + "\xff",
		RequestID:     strings.Repeat("r", maxRequestIDCharacters+1),
		ResponseBody:  []byte(`{"ok":true}`),
	}.bounded()

	if got := []rune(entry.LocationQuery); len(got) != maxLocationQueryCharacters ||
		strings.Contains(entry.LocationQuery, "\xff") {
		t.Errorf("location query has %d characters, want %d and valid UTF-8",
			len(got), maxLocationQueryCharacters)
	}
	if len(entry.RequestID) != maxRequestIDCharacters {
		t.Errorf("request ID has %d characters, want %d", len(entry.RequestID), maxRequestIDCharacters)
	}
	if string(entry.ResponseBody) != `{"ok":true}` {
		t.Errorf("body = %s, want valid JSON kept", entry.ResponseBody)
	}
}

func TestStorableBodyReplacesUnstorableBodies(t *testing.T) {
	testCases := map[string][]byte{
		"too large": []byte(`"` + strings.Repeat("a", maxResponseBodyBytes) + `"`),
		"not JSON":  []byte("<html>"),
	}
	for reason, body := range testCases {
		stored := storableBody(body)
		var replacement map[string]any
		if err := json.Unmarshal(stored, &replacement); err != nil ||
			replacement["not_stored"] != reason {
			t.Errorf("%s: stored %s, want a JSON note saying %q", reason, stored, reason)
		}
	}
}

func newTestQueue(store Store, size int, log *resultLog) *Queue {
	return NewQueue(store, size, time.Second, log.record, slog.New(slog.DiscardHandler))
}

func TestQueueStoresEntriesAndDrainsOnClose(t *testing.T) {
	store := &recordingStore{}
	log := &resultLog{}
	queue := newTestQueue(store, 10, log)
	go queue.Run()

	for _, requestID := range []string{"a", "b", "c"} {
		queue.Enqueue(context.Background(), Entry{RequestID: requestID, ResponseBody: []byte("{}")})
	}
	ctx, cancel := context.WithTimeout(context.Background(), testWaitTimeout)
	defer cancel()
	if err := queue.Close(ctx); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	if stored := store.stored(); len(stored) != 3 || log.count(ResultWritten) != 3 {
		t.Errorf("stored %d entries with %d written, want 3 and 3",
			len(stored), log.count(ResultWritten))
	}
	queue.Enqueue(context.Background(), Entry{})
	if log.count(ResultDropped) != 1 {
		t.Error("an entry after Close was not counted as dropped")
	}
}

// TestQueueStoresEntriesWhileRunning waits for the write before closing. The other tests
// close at once, so Run may see the stop first and leave every entry to the drain.
func TestQueueStoresEntriesWhileRunning(t *testing.T) {
	store := &recordingStore{}
	log := &resultLog{}
	queue := newTestQueue(store, 1, log)
	go queue.Run()
	defer func() { _ = queue.Close(context.Background()) }()

	queue.Enqueue(context.Background(), Entry{RequestID: "while-running"})
	deadline := time.Now().Add(testWaitTimeout)
	for log.count(ResultWritten) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the running queue did not store the entry before Close")
		}
		time.Sleep(time.Millisecond)
	}
	if stored := store.stored(); len(stored) != 1 || stored[0].RequestID != "while-running" {
		t.Errorf("stored = %v, want the one entry", stored)
	}
}

func TestQueueDropsWhenFullInsteadOfBlocking(t *testing.T) {
	store := &recordingStore{block: make(chan struct{})}
	log := &resultLog{}
	queue := newTestQueue(store, 1, log)
	// Not running: the single slot fills and the next entry must be dropped at once.
	queue.Enqueue(context.Background(), Entry{RequestID: "kept"})
	queue.Enqueue(context.Background(), Entry{RequestID: "dropped"})

	if log.count(ResultDropped) != 1 {
		t.Errorf("dropped %d entries, want 1", log.count(ResultDropped))
	}
	close(store.block)
}

func TestQueueCountsAndLogsFailedWrites(t *testing.T) {
	store := &recordingStore{err: errors.New("connection refused")}
	log := &resultLog{}
	logOutput := &bytes.Buffer{}
	queue := NewQueue(store, 1, time.Second, log.record, slog.New(slog.NewJSONHandler(logOutput, nil)))
	go queue.Run()
	queue.Enqueue(context.Background(), Entry{RequestID: "request-9"})
	_ = queue.Close(context.Background())

	if log.count(ResultFailed) != 1 || !strings.Contains(logOutput.String(), "request-9") ||
		!strings.Contains(logOutput.String(), "connection refused") ||
		!strings.Contains(logOutput.String(), `"duration_ms":`) {
		t.Errorf("failed = %d, log = %q; want the failure counted and logged",
			log.count(ResultFailed), logOutput.String())
	}
}

func TestQueueCloseGivesUpAtTheDeadline(t *testing.T) {
	store := &recordingStore{block: make(chan struct{})}
	defer close(store.block)
	queue := newTestQueue(store, 1, &resultLog{})
	go queue.Run()
	queue.Enqueue(context.Background(), Entry{})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := queue.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Close() error = %v, want the deadline", err)
	}
}

// fakeQuerier records the parameters of the last insert, or fails with err.
type fakeQuerier struct {
	params sqlcdb.InsertLookupParams
	err    error
}

func (querier *fakeQuerier) InsertLookup(
	_ context.Context, params sqlcdb.InsertLookupParams,
) error {
	querier.params = params
	return querier.err
}

func TestMySQLStoreMapsEntriesToParameters(t *testing.T) {
	querier := &fakeQuerier{}
	requestedAt := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	err := NewMySQLStore(querier).Insert(context.Background(), Entry{
		RequestedAt: requestedAt, RequestID: "r", TraceID: "t", LocationQuery: "London",
		StatusCode: 200, Duration: 1500 * time.Microsecond, ResponseBody: []byte("{}"),
	})
	if err != nil {
		t.Fatalf("Insert() error = %v", err)
	}
	want := sqlcdb.InsertLookupParams{
		RequestedAt: requestedAt, RequestID: "r",
		TraceID: sql.NullString{String: "t", Valid: true}, LocationQuery: "London",
		StatusCode: 200, DurationMs: 1.5, ResponseBody: json.RawMessage("{}"),
	}
	if querier.params.RequestedAt != want.RequestedAt || querier.params.TraceID != want.TraceID ||
		querier.params.DurationMs != want.DurationMs || querier.params.StatusCode != 200 ||
		string(querier.params.ResponseBody) != "{}" {
		t.Errorf("params = %+v, want %+v", querier.params, want)
	}

	_ = NewMySQLStore(querier).Insert(context.Background(), Entry{})
	if querier.params.TraceID.Valid {
		t.Error("an empty trace ID was stored as a value, want NULL")
	}
}

func TestMySQLStoreWrapsErrors(t *testing.T) {
	querier := &fakeQuerier{err: errors.New("deadlock")}
	err := NewMySQLStore(querier).Insert(context.Background(), Entry{})
	if err == nil || !strings.Contains(err.Error(), "insert lookup: deadlock") {
		t.Errorf("Insert() error = %v, want the query error wrapped", err)
	}
}

// failingMeterProvider hands out meters that cannot create instruments.
type failingMeterProvider struct {
	noop.MeterProvider
}

func (failingMeterProvider) Meter(string, ...metric.MeterOption) metric.Meter {
	return failingMeter{}
}

type failingMeter struct {
	noop.Meter
}

func (failingMeter) Int64ObservableCounter(
	string, ...metric.Int64ObservableCounterOption,
) (metric.Int64ObservableCounter, error) {
	return nil, errors.New("instrument refused")
}

func (failingMeter) Int64ObservableGauge(
	string, ...metric.Int64ObservableGaugeOption,
) (metric.Int64ObservableGauge, error) {
	return nil, errors.New("instrument refused")
}

func (failingMeter) Int64ObservableUpDownCounter(
	string, ...metric.Int64ObservableUpDownCounterOption,
) (metric.Int64ObservableUpDownCounter, error) {
	return nil, errors.New("instrument refused")
}

func (failingMeter) Float64ObservableCounter(
	string, ...metric.Float64ObservableCounterOption,
) (metric.Float64ObservableCounter, error) {
	return nil, errors.New("instrument refused")
}

func unreachableConfig() *mysql.Config {
	config := mysql.NewConfig()
	config.Net = "tcp"
	// Nothing listens on port 1, so connections are refused at once.
	config.Addr = "127.0.0.1:1"
	config.Timeout = time.Second
	return config
}

func TestOpenReportsEachFailure(t *testing.T) {
	invalidTLS := unreachableConfig()
	invalidTLS.TLSConfig = "no-such-registered-config"

	testCases := []struct {
		name             string
		options          OpenOptions
		wantErrorContain string
	}{
		{
			name:             "connector",
			options:          OpenOptions{Config: invalidTLS},
			wantErrorContain: "mysql connector",
		},
		{
			name: "pool metrics",
			options: OpenOptions{Config: unreachableConfig(), MaxOpenConnections: 1,
				TracerProvider: tracenoop.NewTracerProvider(), MeterProvider: failingMeterProvider{}},
			wantErrorContain: "mysql pool metrics",
		},
		{
			name: "unreachable server",
			options: OpenOptions{Config: unreachableConfig(), MaxOpenConnections: 1,
				TracerProvider: tracenoop.NewTracerProvider(), MeterProvider: noop.NewMeterProvider()},
			wantErrorContain: "mysql ping",
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_, _, err := Open(context.Background(), testCase.options)
			if err == nil || !strings.Contains(err.Error(), testCase.wantErrorContain) {
				t.Errorf("Open() error = %v, want it to contain %q", err, testCase.wantErrorContain)
			}
		})
	}
}

func TestMigrateReportsMissingMigrationsAndClosedDatabases(t *testing.T) {
	closedDatabase, err := sql.Open("mysql", unreachableConfig().FormatDSN())
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	_ = closedDatabase.Close()

	ctx := context.Background()
	if err := Migrate(ctx, closedDatabase, fstest.MapFS{}); err == nil ||
		!strings.Contains(err.Error(), "migrations") {
		t.Errorf("Migrate(no migrations) error = %v, want a migrations error", err)
	}
	if err := Migrate(ctx, closedDatabase, MigrationFiles); err == nil ||
		!strings.Contains(err.Error(), "migration connection") {
		t.Errorf("Migrate(closed database) error = %v, want a connection error", err)
	}
}

func TestDrainStoresEveryQueuedEntry(t *testing.T) {
	store := &recordingStore{}
	queue := newTestQueue(store, 3, &resultLog{})
	for range 3 {
		queue.Enqueue(context.Background(), Entry{ResponseBody: []byte("{}")})
	}
	queue.drain()
	if stored := store.stored(); len(stored) != 3 {
		t.Errorf("drain stored %d entries, want 3", len(stored))
	}
}

func TestQueueWritesInTheRequestTraceAndLogsTheQueryDuration(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	requestSpan := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID})
	store := &recordingStore{}
	logOutput := &bytes.Buffer{}
	queue := NewQueue(store, 1, time.Second, (&resultLog{}).record,
		slog.New(slog.NewJSONHandler(logOutput, nil)))
	go queue.Run()
	queue.Enqueue(context.Background(), Entry{RequestID: "request-3", SpanContext: requestSpan})
	_ = queue.Close(context.Background())

	if len(store.spanContexts) != 1 || !store.spanContexts[0].Equal(requestSpan) {
		t.Errorf("write spans = %v, want the request's span %v", store.spanContexts, requestSpan)
	}
	var record map[string]any
	if err := json.Unmarshal(logOutput.Bytes(), &record); err != nil {
		t.Fatalf("log %q is not one JSON record: %v", logOutput, err)
	}
	_, hasDuration := record["duration_ms"].(float64)
	_, hasQueueWait := record["queue_wait_ms"].(float64)
	if record["msg"] != "lookup log written" || record["level"] != "INFO" ||
		record["request_id"] != "request-3" || !hasDuration || !hasQueueWait {
		t.Errorf("record = %v, want an INFO write record with both durations", record)
	}
}
