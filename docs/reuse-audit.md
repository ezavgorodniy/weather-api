---
type: reference
audience: [reviewers, developers]
---

# Build-or-reuse audit

Each hand-written component, the existing solutions checked against it, and the decision.
Figures were read from GitHub and the Go module proxy on 2026-12-30: stars, latest version,
last push, and licence. Decisions that change the code are recorded in the commit that makes
the change.

## Already reused

These come from established projects and were not reimplemented:

| Concern | Library |
|---|---|
| Metrics and traces, HTTP instrumentation | OpenTelemetry Go and `otelhttp` |
| Prometheus exposition, runtime collectors | `prometheus/client_golang` |
| HTTP server and models from the spec | `oapi-codegen` with `oapi-codegen/runtime` |
| Contract tests against the spec | `getkin/kin-openapi` |
| API documentation UI | Swagger UI, the official `swagger-ui-dist` release vendored into the binary ([ADR 0008](adr/0008-vendored-swagger-ui.md)) |
| Structured logging, HTML templating, routing | Go standard library: `log/slog`, `html/template`, `net/http` |

## Hand-written components

| Component | Size | Existing solutions checked | Decision |
|---|---|---|---|
| Open-Meteo client, `internal/provider/openmeteo` | 218 lines | No official Go SDK: [open-meteo/sdk](https://github.com/open-meteo/sdk) covers C#, Java, Kotlin, Python, Swift, and TypeScript. [HectorMalot/omgo](https://github.com/HectorMalot/omgo): 46 stars, v0.2.1, MIT. Others have under 10 stars | **Keep.** omgo has no geocoding, reads bodies with an unbounded `io.ReadAll`, which would undo the 1 MiB cap, and its errors do not map to the timeout and unavailable classes the API needs |
| Retrying transport, `internal/retry` | 120 lines | [failsafe-go](https://github.com/failsafe-go/failsafe-go): 2,280 stars, v0.9.9 (2026-12-21), MIT, `http.RoundTripper` integration, retry with backoff and jitter, retry listeners, per-attempt timeouts, circuit breaker, bounded drain of failed bodies. [hashicorp/go-retryablehttp](https://github.com/hashicorp/go-retryablehttp): 2,366 stars, v0.7.8, MPL-2.0, its own client type. [avast/retry-go](https://github.com/avast/retry-go) and [cenkalti/backoff](https://github.com/cenkalti/backoff): generic retry loops without HTTP semantics | **Replaced with failsafe-go** on 2026-12-30 ([ADR 0010](adr/0010-retries-with-failsafe-go.md)). `internal/retry` is now an adapter that keeps the ADR 0003 policy; failsafe-go also provides the circuit breaker in the TODO |
| Dependency health checker, `internal/health` | 115 lines | [alexliesenfeld/health](https://github.com/alexliesenfeld/health): 833 stars, v0.8.1 (2025-06-21), MIT, periodic checks, `MaxContiguousFails`, status listeners, per-check timeouts, only testify as a dependency. [hellofresh/health-go](https://github.com/hellofresh/health-go): 588 stars, v5.5.5, Apache-2.0, checks run on request. [heptiolabs/healthcheck](https://github.com/heptiolabs/healthcheck): archived | **Keep** ([ADR 0009](adr/0009-keep-health-checker.md)). alexliesenfeld/health matches every feature, but has had no release for 18 months and is pre-1.0, and the hand-written checker is small and fully tested |
| Configuration loading, `internal/config` | 310 lines | [caarlos0/env](https://github.com/caarlos0/env): 6,378 stars, v11.4.2 (2026-11-02), MIT, no dependencies, struct tags with defaults, durations and `encoding.TextUnmarshaler` types such as `slog.Level`, an injectable environment map, all errors reported at once. [sethvargo/go-envconfig](https://github.com/sethvargo/go-envconfig): 1,239 stars, v2.0.0, Apache-2.0. [kelseyhightower/envconfig](https://github.com/kelseyhightower/envconfig): no release since v1.4.0 in 2019. [knadh/koanf](https://github.com/knadh/koanf), Viper: more than the service needs | **Replaced parsing with caarlos0/env** on 2026-12-30: struct tags hold the variable names and defaults, and the cross-field rules stay as validation after parsing. `internal/config` went from 310 to 203 lines |
| Running two listeners together, `serveAll` in `internal/app` | 20 lines | [golang.org/x/sync/errgroup](https://pkg.go.dev/golang.org/x/sync/errgroup): maintained by the Go team, already in the module graph. [oklog/run](https://github.com/oklog/run): 1,723 stars | **Replaced with errgroup** on 2026-12-30. `errgroup.WithContext` is the idiomatic form of "run these, stop all when one fails" |
| Trace-correlating log handler, `internal/observability/logging.go` | 25 lines | [remychantenay/slog-otel](https://github.com/remychantenay/slog-otel): 140 stars, adds trace and span IDs. The OpenTelemetry `otelslog` bridge sends logs to an OpenTelemetry pipeline, a different purpose | **Keep.** The handler also adds the request ID; a dependency would replace 25 lines |
| Upstream call and request metrics, `internal/observability/upstream.go` | 134 lines | `otelhttp` client metrics: `http.client.request.duration` counts each try by status code, but only on clients it wraps, with `error.type` set to Go type names, and with no notion of a call made of several tries or of what the call was for. failsafe-go's event listeners report retries, already used for `upstream_retries_total` | **Keep `otelhttp` and add two counters on top**: calls by outcome, classified where the response is understood, and requests by purpose, so health probes, which no existing instrumentation covers, are counted with lookups |
| Request ID, access log, recovery, security headers | 115 lines | [go-chi/chi](https://github.com/go-chi/chi) middleware: `RequestID` accepts any incoming value unvalidated, and `Recoverer` writes plain text outside slog. [go-chi/httplog](https://github.com/go-chi/httplog): 321 stars, slog access logs. [unrolled/secure](https://github.com/unrolled/secure): 2,363 stars, security headers | **Keep.** The chi versions would undo the request-ID validation from the security review; httplog and secure each replace about 20 lines and would still need the route, truncation, and probe-skipping behaviour |
| Response caching, `internal/cache` | 169 lines of decorators | [eko/gocache](https://github.com/eko/gocache): 2,892 stars, lib v4.4.0 (2026-09-08), MIT, store modules for Redis, Valkey, Redis Cluster, rueidis, Memcache, ristretto, and others, request coalescing in `LoadableCache`. [viccon/sturdyc](https://github.com/viccon/sturdyc): 1,290 stars, v1.2.0, MIT, built-in coalescing, negative caching, and early refresh, but a Redis adapter to write. [go-redis/cache](https://github.com/go-redis/cache): no release since 2023. ristretto, otter, ttlcache, golang-lru, bigcache, freecache: in-memory only | **Use eko/gocache** with its ristretto store ([ADR 0011](adr/0011-caching-with-gocache.md)). Its Prometheus metrics are not used: they publish totals as a gauge and its statistics are read without synchronization |
| Lookup log storage, `internal/lookuplog` | 320 lines | Driver: [go-sql-driver/mysql](https://github.com/go-sql-driver/mysql) (15.3k stars, v1.11.0), the standard; [go-mysql-org/go-mysql](https://github.com/go-mysql-org/go-mysql) targets replication tools. Queries: [sqlc](https://github.com/sqlc-dev/sqlc) (18.7k, v1.32.0), [sqlx](https://github.com/jmoiron/sqlx) (17.7k, v1.4.0 from 2024), [GORM](https://github.com/go-gorm/gorm) (40k), [ent](https://github.com/ent/ent), [bun](https://github.com/uptrace/bun). Migrations: [golang-migrate](https://github.com/golang-migrate/migrate) (19.2k, v4.20.1), [goose](https://github.com/pressly/goose) (11.9k), [Atlas](https://github.com/ariga/atlas). Instrumentation: [XSAM/otelsql](https://github.com/XSAM/otelsql) (v0.44.0), uptrace otelsql. Tests: [go-sqlmock](https://github.com/DATA-DOG/go-sqlmock), [testcontainers-go](https://github.com/testcontainers/testcontainers-go) | **Use go-sql-driver/mysql, sqlc, golang-migrate, XSAM/otelsql, go-sqlmock, and testcontainers-go** ([ADR 0012](adr/0012-lookup-log-in-mysql.md)). The bounded write queue is hand-written: a buffered channel and a goroutine are the standard-library idiom, and no library adds to it |
| WMO weather code descriptions, `internal/weather/codes.go` | 63 lines | Only as part of omgo | **Keep.** Not worth a client dependency |
| Container `healthcheck` subcommand, `internal/app/execute.go` | 67 lines | Distroless has no shell or curl; the common practice is a subcommand in the binary | **Keep** |

## How to repeat this audit

Before building a component, check in this order: the Go standard library, `golang.org/x`,
the vendor's own SDK, then established libraries. For each candidate, record its maintenance
(latest release and push), licence, dependencies, and fit with the service's constraints:
bounded inputs, typed errors, injected dependencies for testing, and OpenTelemetry
instrumentation. Add the component and decision to the table above.
