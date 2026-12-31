---
type: explanation
audience: [reviewers, developers, operators]
---

# ADR 0012: Log lookup responses to MySQL

Status: accepted. The MySQL version is superseded by [ADR 0013](0013-mysql-9-7-lts.md), which
moves it to 9.7 LTS.

## Context

The assignment's bonus asks for responses to be logged to a MySQL or Postgres table, with the
connection instrumented. The [security reference](../security.md#rules-for-the-database-phase)
set rules for that phase: bound parameters only, strict `utf8mb4`, capped values, no trust in
client-chosen headers, a bounded asynchronous writer, and least-privilege credentials. The
[build-or-reuse audit](../reuse-audit.md) compared the libraries for each layer.

## Decision

Log every `GET /weather/{location}` response to a `weather_lookups` table in MySQL, 9.7 LTS since
[ADR 0013](0013-mysql-9-7-lts.md), when `MYSQL_DSN` is set:

| Layer | Choice | Why |
|---|---|---|
| Driver | [go-sql-driver/mysql](https://github.com/go-sql-driver/mysql) v1.11 | The standard `database/sql` driver for MySQL |
| Queries | [sqlc](https://sqlc.dev/) v1.32, pinned as a Go tool | SQL is the source of truth; generated code binds every value and is checked against the schema at generation time |
| Migrations | [golang-migrate](https://github.com/golang-migrate/migrate) v4.20 | Embedded SQL files applied at startup; sqlc reads the same files as its schema |
| Instrumentation | [XSAM/otelsql](https://github.com/XSAM/otelsql) v0.44 | A span per query, query duration metrics, and connection pool metrics such as `db_sql_connection_open` |
| Tests | [go-sqlmock](https://github.com/DATA-DOG/go-sqlmock) and [testcontainers-go](https://golang.testcontainers.org/) | Unit tests run without a database; integration tests run the real SQL against a MySQL container |

How it works:

- A middleware captures the status, body, request and trace IDs, location query, and duration
  of each lookup response, and hands them to a queue. It runs inside the request ID and trace
  middleware and outside panic recovery, so it sees the final status.
- The queue holds up to `LOOKUP_LOG_QUEUE_SIZE` entries and writes them on its own goroutine,
  each within `LOOKUP_LOG_WRITE_TIMEOUT`. A full queue drops new entries rather than delaying
  requests. Results are counted in `weather_lookup_log_entries_total{result}` as `written`,
  `failed`, or `dropped`.
- Each write runs in the trace of the request it records, as a child of its server span, so
  its otelsql spans and its `lookup log written` line, with the insert's duration, share the
  request's `trace_id`. The write has its own deadline, because the request's has passed.
- Before the insert, text is made valid UTF-8 and cut to its column length, and a body that is
  not JSON or exceeds 16 KiB is replaced by a short note. The `JSON` column stores bodies
  normalized, with MySQL's own spacing and key order.
- Migrations run on one connection borrowed from the pool. golang-migrate otherwise holds a
  pool connection indefinitely, and closing a migrator built from the whole pool closes it.
- At startup the service connects and migrates, and fails if it cannot. It logs which way it
  runs: `info` with a database, `warn` without one, and `error` before exiting when the
  database is unusable. At shutdown, after the servers stop, the queue drains and the pool
  closes, within `SHUTDOWN_TIMEOUT`.
- A database outage while running does not affect lookups or readiness: writes fail, and are
  counted and logged.

## Consequences

- Without `MYSQL_DSN` the service behaves as before, so it runs with no database.
- An outage at startup stops the service from starting, which makes a wrong DSN obvious; an
  outage later loses entries rather than requests.
- The coverage gate and the end-to-end suite need Docker, for the MySQL containers.
- Rows are kept forever until retention is added, which is in the TODO.
- In production, run migrations as a deployment step with `MYSQL_MIGRATE=false`, and give the
  service a user that can only insert into `weather_lookups`.
