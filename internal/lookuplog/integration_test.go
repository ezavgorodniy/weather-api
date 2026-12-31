//go:build integration

package lookuplog

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/testcontainers/testcontainers-go"
	mysqlcontainer "github.com/testcontainers/testcontainers-go/modules/mysql"
	"go.opentelemetry.io/otel/metric/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// mysqlImage must match the mysql image in compose.yaml; TestImageMatchesCompose checks it.
const mysqlImage = "mysql:9.7@" +
	"sha256:5f4a2cb7e07ec00c119d129fea05b4f6013017ff1967eec9754c33dbb076be96"

// startMySQL starts a MySQL container for the test and returns its parsed DSN.
func startMySQL(t *testing.T) *mysql.Config {
	t.Helper()
	ctx := context.Background()
	container, err := mysqlcontainer.Run(ctx, mysqlImage,
		mysqlcontainer.WithDatabase("weather"),
		mysqlcontainer.WithUsername("weather"),
		mysqlcontainer.WithPassword("weather"))
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start MySQL: %v", err)
	}
	dsn, err := container.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}
	config, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	return config
}

func TestImageMatchesCompose(t *testing.T) {
	compose, err := os.ReadFile("../../compose.yaml")
	if err != nil {
		t.Fatalf("read compose.yaml: %v", err)
	}
	if !strings.Contains(string(compose), "image: "+mysqlImage) {
		t.Errorf("compose.yaml does not use %s; keep the two pins together", mysqlImage)
	}
}

func TestEntriesAreStoredInMySQL(t *testing.T) {
	config := startMySQL(t)
	ctx := context.Background()
	spanRecorder := tracetest.NewSpanRecorder()

	database, closeDatabase, err := Open(ctx, OpenOptions{
		Config:             config,
		MaxOpenConnections: 2,
		TracerProvider:     sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRecorder)),
		MeterProvider:      noop.NewMeterProvider(),
	})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() {
		if err := closeDatabase(); err != nil {
			t.Errorf("close: %v", err)
		}
	}()

	if err := Migrate(ctx, database, MigrationFiles); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	// A second run finds nothing to do, which is not an error.
	if err := Migrate(ctx, database, MigrationFiles); err != nil {
		t.Fatalf("Migrate() again error = %v", err)
	}

	requestedAt := time.Date(2026, 12, 30, 12, 0, 0, 123_000_000, time.UTC)
	entry := Entry{
		RequestedAt:   requestedAt,
		RequestID:     "integration-1",
		TraceID:       "4bf92f3577b34da6a3ce929d0e0e4736",
		LocationQuery: "O'Fallon; DROP TABLE weather_lookups; --",
		StatusCode:    404,
		Duration:      2500 * time.Microsecond,
		ResponseBody:  []byte(`{"error":{"code":"location_not_found"}}`),
	}.bounded()
	traceID, _ := trace.TraceIDFromHex(entry.TraceID)
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	requestSpan := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	})
	insertContext := trace.ContextWithSpanContext(ctx, requestSpan)
	if err := NewMySQLStore(NewQueries(database)).Insert(insertContext, entry); err != nil {
		t.Fatalf("Insert() error = %v", err)
	}
	// The insert's spans join the request's trace, so a trace shows the database time.
	var insertSpans []string
	for _, span := range spanRecorder.Ended() {
		if span.Parent().SpanID() == spanID && span.SpanContext().TraceID() == traceID {
			insertSpans = append(insertSpans, span.Name())
		}
	}
	if len(insertSpans) == 0 {
		t.Errorf("no database span joined the request's trace; spans = %v", spanRecorder.Ended())
	}

	var stored struct {
		requestedAt   time.Time
		traceID       sql.NullString
		locationQuery string
		statusCode    int
		durationMs    float64
		responseBody  []byte
	}
	row := database.QueryRowContext(ctx, `SELECT requested_at, trace_id, location_query,
		status_code, duration_ms, response_body FROM weather_lookups WHERE request_id = ?`,
		"integration-1")
	if err := row.Scan(&stored.requestedAt, &stored.traceID, &stored.locationQuery,
		&stored.statusCode, &stored.durationMs, &stored.responseBody); err != nil {
		t.Fatalf("read back: %v", err)
	}

	var body map[string]any
	if !stored.requestedAt.Equal(requestedAt) || stored.traceID.String != entry.TraceID ||
		stored.locationQuery != entry.LocationQuery || stored.statusCode != 404 ||
		stored.durationMs != 2.5 || json.Unmarshal(stored.responseBody, &body) != nil {
		t.Errorf("stored %+v, want the entry back unchanged", stored)
	}
	// The hostile-looking query was stored as data, not run: the table still exists.
	var count int
	if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM weather_lookups").
		Scan(&count); err != nil || count != 1 {
		t.Errorf("count = %d, %v; want 1 row and the table intact", count, err)
	}
}

func TestMigrateReportsDriverAndMigrationFailures(t *testing.T) {
	config := startMySQL(t)
	ctx := context.Background()
	open := func(t *testing.T, config *mysql.Config) *sql.DB {
		t.Helper()
		database, closeDatabase, err := Open(ctx, OpenOptions{
			Config: config, MaxOpenConnections: 2,
			TracerProvider: tracenoop.NewTracerProvider(), MeterProvider: noop.NewMeterProvider(),
		})
		if err != nil {
			t.Fatalf("Open() error = %v", err)
		}
		t.Cleanup(func() { _ = closeDatabase() })
		return database
	}

	// Without a database in the DSN, golang-migrate cannot tell where to migrate.
	noDatabase := config.Clone()
	noDatabase.DBName = ""
	if err := Migrate(ctx, open(t, noDatabase), MigrationFiles); err == nil ||
		!strings.Contains(err.Error(), "migration driver") {
		t.Errorf("Migrate(no database) error = %v, want a driver error", err)
	}

	brokenMigrations := fstest.MapFS{
		"migrations/000001_broken.up.sql":   {Data: []byte("CREATE TABLE (")},
		"migrations/000001_broken.down.sql": {Data: []byte("SELECT 1")},
	}
	if err := Migrate(ctx, open(t, config), brokenMigrations); err == nil ||
		!strings.Contains(err.Error(), "migrate:") {
		t.Errorf("Migrate(broken) error = %v, want a migration error", err)
	}
}
