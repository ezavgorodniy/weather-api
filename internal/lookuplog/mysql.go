package lookuplog

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/XSAM/otelsql"
	"github.com/go-sql-driver/mysql"
	"github.com/golang-migrate/migrate/v4"
	migratemysql "github.com/golang-migrate/migrate/v4/database/mysql"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/ezavgorodniy/weather-api/internal/lookuplog/sqlcdb"
)

// MigrationFiles holds the schema migrations, embedded so the binary can apply them.
//
//go:embed migrations/*.sql
var MigrationFiles embed.FS

// migrationsDirectory is where the migrations sit within MigrationFiles.
const migrationsDirectory = "migrations"

// MySQLStore inserts entries into the weather_lookups table.
type MySQLStore struct {
	queries sqlcdb.Querier
}

var _ Store = (*MySQLStore)(nil)

// NewMySQLStore returns a MySQLStore that writes through queries.
func NewMySQLStore(queries sqlcdb.Querier) *MySQLStore {
	return &MySQLStore{queries: queries}
}

// Insert stores entry. The generated query binds every value as a parameter, so no value is
// ever part of the SQL text.
func (store *MySQLStore) Insert(ctx context.Context, entry Entry) error {
	err := store.queries.InsertLookup(ctx, sqlcdb.InsertLookupParams{
		RequestedAt:   entry.RequestedAt,
		RequestID:     entry.RequestID,
		TraceID:       sql.NullString{String: entry.TraceID, Valid: entry.TraceID != ""},
		LocationQuery: entry.LocationQuery,
		StatusCode:    uint16(entry.StatusCode), //nolint:gosec // HTTP status codes fit.
		DurationMs:    float64(entry.Duration) / float64(time.Millisecond),
		ResponseBody:  entry.ResponseBody,
	})
	if err != nil {
		return fmt.Errorf("insert lookup: %w", err)
	}
	return nil
}

// OpenOptions configures Open.
type OpenOptions struct {
	// Config is the parsed DSN. Open forces the settings the schema depends on.
	Config             *mysql.Config
	MaxOpenConnections int
	TracerProvider     trace.TracerProvider
	MeterProvider      metric.MeterProvider
}

// Open connects to MySQL through otelsql, so every query is a span and the connection pool
// is reported as metrics, and checks that the database answers. closeDatabase stops the pool
// metrics and closes the pool.
func Open(
	ctx context.Context, options OpenOptions,
) (database *sql.DB, closeDatabase func() error, err error) {
	connectorConfig := options.Config.Clone()
	// DATETIME columns scan into time.Time, and times are stored in UTC whatever the
	// server's zone.
	connectorConfig.ParseTime = true
	connectorConfig.Loc = time.UTC
	connector, err := mysql.NewConnector(connectorConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("mysql connector: %w", err)
	}

	telemetryOptions := []otelsql.Option{
		// Identifies MySQL on spans and metrics, per the OpenTelemetry conventions.
		otelsql.WithAttributes(attribute.String("db.system.name", "mysql")),
		otelsql.WithTracerProvider(options.TracerProvider),
		otelsql.WithMeterProvider(options.MeterProvider),
	}
	database = otelsql.OpenDB(connector, telemetryOptions...)
	database.SetMaxOpenConns(options.MaxOpenConnections)
	database.SetMaxIdleConns(options.MaxOpenConnections)

	poolMetrics, err := otelsql.RegisterDBStatsMetrics(database, telemetryOptions...)
	if err != nil {
		_ = database.Close()
		return nil, nil, fmt.Errorf("mysql pool metrics: %w", err)
	}
	if err := database.PingContext(ctx); err != nil {
		_ = poolMetrics.Unregister()
		_ = database.Close()
		return nil, nil, fmt.Errorf("mysql ping: %w", err)
	}

	closeDatabase = func() error {
		return errors.Join(poolMetrics.Unregister(), database.Close())
	}
	return database, closeDatabase, nil
}

// Migrate applies every migration in files that the database has not had yet. A database
// that is already current is not an error.
//
// golang-migrate holds its connection until it is closed, and closing a migrator built from a
// whole *sql.DB closes the pool. So it gets one connection borrowed from the pool, which is
// returned when migrating ends.
func Migrate(ctx context.Context, database *sql.DB, files fs.FS) error {
	source, err := iofs.New(files, migrationsDirectory)
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	connection, err := database.Conn(ctx)
	if err != nil {
		return fmt.Errorf("migration connection: %w", err)
	}
	driver, err := migratemysql.WithConnection(ctx, connection, &migratemysql.Config{})
	if err != nil {
		_ = connection.Close()
		return fmt.Errorf("migration driver: %w", err)
	}
	migrator, err := migrate.NewWithInstance("iofs", source, "mysql", driver)
	if err == nil {
		err = migrator.Up()
		// Closes the source and the borrowed connection, not the pool.
		sourceErr, connectionErr := migrator.Close()
		if !errors.Is(err, migrate.ErrNoChange) {
			err = errors.Join(err, sourceErr, connectionErr)
		}
	}
	if err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// NewQueries returns the generated queries over database.
func NewQueries(database *sql.DB) sqlcdb.Querier {
	return sqlcdb.New(database)
}
