# weather-api

[![CI](https://github.com/ezavgorodniy/weather-api/actions/workflows/ci.yml/badge.svg)](https://github.com/ezavgorodniy/weather-api/actions/workflows/ci.yml)

A Go HTTP service that returns the current weather for a named location, using the free
[Open-Meteo](https://open-meteo.com/) API. It answers a take-home assessment for a Principal
Infrastructure and Site Reliability Engineer role, so the focus is on what surrounds the vendor
call: observability, failure handling, health checks, and Prometheus metrics. Reviewers and anyone
running the service locally are the audience.

It serves `GET /weather/{location}`, with liveness at `GET /livez`, Open-Meteo health at
`GET /health`, readiness at `GET /ready`, and Prometheus metrics at `GET /metrics`. It retries
transient upstream failures, writes JSON logs correlated by trace and request ID, exports
OpenTelemetry traces when an OTLP endpoint is set, and shuts down gracefully on `SIGINT` and
`SIGTERM`. Geocoding results and forecasts are cached in memory, so a repeated lookup makes no
upstream calls, and every lookup response can be logged to MySQL.

## Owner

Yevhen Zavhorodnii ([@ezavgorodniy](https://github.com/ezavgorodniy)). Open a GitHub issue for
questions.

## Getting started

You need Go 1.27.5 or later (`go version`), the first 1.27 release without GO-2026-7052. For `make check` you also need
[golangci-lint](https://golangci-lint.run/) v2 and a running Docker, because the integration
tests and the end-to-end suite start MySQL containers.

```shell
make run                               # serves on :8080
curl -s localhost:8080/weather/London  # current weather as JSON
curl -s localhost:8080/health          # Open-Meteo health, probed in the background
curl -s localhost:8080/metrics         # Prometheus metrics
open http://localhost:8080/swagger     # Swagger UI for the API
make check                             # generated-code check, format, vet, lint, 100% coverage, build
make generate                          # regenerate the server after editing api/openapi.yaml
make e2e                               # end-to-end suite against a stub Open-Meteo
make e2e-live                          # end-to-end suite against the real Open-Meteo
```

`make run` does not log lookups. To log every lookup response to MySQL, use `make run-mysql`
instead: it starts MySQL 9.7 LTS from `compose.yaml` on `127.0.0.1:13306`, with the local-only
user and password `weather`, and runs the service against it. The table is created at
startup. In a second terminal:

```shell
make run-mysql                         # MySQL, then the service on :8080 logging to it
curl -s localhost:8080/weather/London  # a lookup to log
make mysql-lookups                     # the 20 most recent logged lookups
make mysql-down                        # stop MySQL and delete its data
```

Set `MYSQL_PORT` if port 13306 is taken, such as `make run-mysql MYSQL_PORT=23306`. To run the
service against another MySQL, set `MYSQL_DSN` yourself; `make mysql-up` starts only the
database.

To run it in a container instead, with Docker:

```shell
make docker-run                        # builds weather-api:local and serves on :8080
make e2e-docker                        # end-to-end suite against the container image
```

[CI](.github/workflows/ci.yml) runs lint, a vulnerability check, the unit tests with the
coverage gate, and the end-to-end suite against both the binary and the image on every push
and pull request. It also scans the image with Trivy and publishes a CycloneDX SBOM. A
nightly run also tests against the real Open-Meteo.

The image is a static binary on distroless, about 21 MB, running as a non-root user.
`make docker-run` and the end-to-end suite also run it with a read-only root filesystem, every
Linux capability dropped, and `no-new-privileges`; use the same settings in production, such as
`readOnlyRootFilesystem`, `capabilities.drop: [ALL]`, and `allowPrivilegeEscalation: false`
in a Kubernetes security context. Its
`HEALTHCHECK` runs `weather-api healthcheck`, which probes `/livez`.

Settings are environment variables:

| Variable | Default | Meaning |
|---|---|---|
| `HTTP_ADDRESS` | `:8080` | Address the server listens on |
| `ADMIN_HTTP_ADDRESS` | unset | When set, such as `:9090`, `/metrics` and the probes move to this address and `HTTP_ADDRESS` serves only the API and Swagger UI. Set it in production |
| `HTTP_READ_HEADER_TIMEOUT` | `5s` | Time allowed to read request headers |
| `HTTP_READ_TIMEOUT` | `10s` | Time allowed to read the whole request |
| `HTTP_WRITE_TIMEOUT` | `15s` | Time allowed to write the response |
| `HTTP_IDLE_TIMEOUT` | `60s` | Keep-alive idle limit |
| `SHUTDOWN_TIMEOUT` | `10s` | Grace period for in-flight requests on shutdown |
| `UPSTREAM_TIMEOUT` | `5s` | Limit for each Open-Meteo call, retries included; twice it must be below `HTTP_WRITE_TIMEOUT` |
| `UPSTREAM_ATTEMPT_TIMEOUT` | `2s` | Limit for one try of an Open-Meteo call |
| `UPSTREAM_MAX_ATTEMPTS` | `3` | Tries per Open-Meteo call, including the first (1 to 10) |
| `UPSTREAM_RETRY_BASE_DELAY` | `100ms` | Backoff before the first retry; doubles per retry |
| `UPSTREAM_RETRY_MAX_DELAY` | `1s` | Backoff cap |
| `OPEN_METEO_GEOCODING_URL` | `https://geocoding-api.open-meteo.com/v1/search` | Geocoding endpoint |
| `OPEN_METEO_FORECAST_URL` | `https://api.open-meteo.com/v1/forecast` | Forecast endpoint |
| `HEALTH_CHECK_INTERVAL` | `60s` | Time between Open-Meteo health probes |
| `HEALTH_CHECK_TIMEOUT` | `5s` | Limit for each health probe |
| `HEALTH_CHECK_FAILURE_THRESHOLD` | `2` | Consecutive probe failures before Open-Meteo counts as down |
| `CACHE_MAX_ENTRIES` | `10000` | Entries kept in the in-memory cache, for geocoding and forecasts together |
| `CACHE_GEOCODING_TTL` | `24h` | How long a resolved place is cached |
| `CACHE_NOT_FOUND_TTL` | `1h` | How long "no such place" is cached |
| `CACHE_FORECAST_TTL` | `10m` | How long current conditions are cached |
| `MYSQL_DSN` | unset | MySQL DSN, such as `user:password@tcp(host:3306)/weather`; set it to log every lookup response. It holds a password, so it is never logged |
| `MYSQL_MAX_OPEN_CONNECTIONS` | `10` | Connection pool size (1 to 100) |
| `MYSQL_MIGRATE` | `true` | Apply schema migrations at startup; turn off where migrations run as a deployment step |
| `LOOKUP_LOG_QUEUE_SIZE` | `1000` | Responses waiting to be written; beyond it, new ones are dropped and counted |
| `LOOKUP_LOG_WRITE_TIMEOUT` | `2s` | Limit for each database write |
| `LOG_LEVEL` | `info` | Minimum log level: `debug`, `info`, `warn`, or `error` |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | unset | OTLP/HTTP traces URL; unset disables trace export |

## Documentation

- [Assignment brief](docs/assignment.md): the task this repository answers.
- [API reference](api/openapi.yaml): the OpenAPI specification. With the service running, browse
  it at <http://localhost:8080/swagger/>; the document itself is at `/swagger/v1/openapi.yaml`.
- [Observability reference](docs/observability.md): metrics, logs, traces, and health endpoints.
- [Build-or-reuse audit](docs/reuse-audit.md): which components use existing libraries, and why the rest are hand-written.
- [Security reference](docs/security.md): controls, open risks, and rules for the database phase.
- [ADR 0001: weather provider](docs/adr/0001-weather-provider.md): why Open-Meteo.
- [ADR 0002: instrumentation](docs/adr/0002-instrumentation.md): why OpenTelemetry with a Prometheus exporter.
- [ADR 0003: upstream retries](docs/adr/0003-upstream-retries.md): which failures are retried, and how often.
- [ADR 0004: health checks](docs/adr/0004-health-checks.md): what `/livez`, `/health`, and `/ready` each check.
- [ADR 0005: OpenAPI spec-first](docs/adr/0005-openapi-spec-first.md): why the server is generated from the spec.
- [ADR 0006: Swagger UI from a CDN](docs/adr/0006-swagger-ui-from-cdn.md): the `/swagger` paths, and the CDN dependency first accepted for the demonstration.
- [ADR 0008: vendored Swagger UI](docs/adr/0008-vendored-swagger-ui.md): why Swagger UI now ships inside the binary.
- [ADR 0009: health checker](docs/adr/0009-keep-health-checker.md): why the health checker stays hand-written.
- [ADR 0010: retries with failsafe-go](docs/adr/0010-retries-with-failsafe-go.md): how the retry policy is implemented.
- [ADR 0011: caching with gocache](docs/adr/0011-caching-with-gocache.md): what is cached, for how long, and how to move it to Redis.
- [ADR 0012: lookup log in MySQL](docs/adr/0012-lookup-log-in-mysql.md): how responses are logged, and why each library was chosen.
- [ADR 0013: MySQL 9.7 LTS](docs/adr/0013-mysql-9-7-lts.md): why the current LTS release, not the previous one or an Innovation release.
- [ADR 0007: untrusted input](docs/adr/0007-untrusted-input-and-third-parties.md): validation, limits, and what is shared with third parties.
- [Prompt log](docs/prompts.md): every prompt given to the AI assistant, in order.
- [AI conversations](docs/ai-conversations.md): the whole conversation, with the assistant's replies and the questions it asked.
- [Project rules](CLAUDE.md): the rules every change follows.

The documentation is Markdown with relative links between notes, and each note starts with
YAML front matter naming its [Diátaxis](https://diataxis.fr/) type and audience. It reads
best in a tool that follows those links and understands front matter:

- [Obsidian](https://obsidian.md/): open the repository folder as a vault. Front matter shows
  as properties, links navigate between notes, and the graph view shows how the ADRs refer to
  each other.
- Emacs with [markdown-mode](https://jblevins.org/projects/markdown-mode/): `C-c C-o` follows
  a link, and `markdown-live-preview-mode` renders the note.
- GitHub, for reviewing: it renders front matter as a table and the links work in the browser.

## TODO

Planned work, in rough order:

- **External cache: Redis or Valkey.** Each replica has its own in-memory cache, so N
  replicas can call Open-Meteo N times for one place. Replace `cache.NewMemoryStore` with
  gocache's maintained Redis or Valkey store, behind a `CACHE_BACKEND` setting, so replicas
  share cached answers ([ADR 0011](docs/adr/0011-caching-with-gocache.md)). This needs a
  marshaler for the cached types, timeouts so a slow cache never delays a lookup more than
  calling upstream would, falling back to Open-Meteo when the cache is down, and a Redis
  container in the end-to-end suite.
- **Lookup log retention.** Delete `weather_lookups` rows older than a set period, using the
  `requested_at` index. The location a user asked for can be personal data
  ([security reference](docs/security.md#rules-for-the-database-phase)).
- **Fall back to a second weather provider.** When Open-Meteo fails or times out after its
  retries, answer from another provider instead of returning `502` or `504`.
  [MET Norway's Locationforecast](https://api.met.no/weatherapi/locationforecast/2.0/documentation)
  is a candidate: free, keyless, and run by a national weather service, though it has no
  geocoder, so geocoding needs a fallback of its own or stays on Open-Meteo. Build it as a
  decorator over the `weather.Geocoder` and `weather.ConditionsFetcher` interfaces that tries
  providers in order, so the HTTP layer does not change. Report which provider answered in
  logs and metrics, probe both, and become unready only when no provider is up, which also
  softens the fleet-wide outage described in [ADR 0004](docs/adr/0004-health-checks.md).
- **Rate limiting at the edge.** Limit requests per client and in total in front of the
  service, in the API gateway, ingress, or WAF (for example NGINX ingress `limit-req`, Envoy's
  rate limit filter, or a cloud WAF rule), not in the service, which stays focused on fetching
  weather. Inside the service, only the upstream side remains: treat a `429` from Open-Meteo as
  degraded rather than down, so a burst of traffic cannot take every replica out of rotation,
  and let caching keep outbound calls inside the vendor's quota.
- **Circuit breaker.** Stop calling an upstream that is failing, instead of retrying every
  request against it ([ADR 0003](docs/adr/0003-upstream-retries.md)). failsafe-go, which
  already runs the retries, provides one ([ADR 0010](docs/adr/0010-retries-with-failsafe-go.md)).

### Optimisation

- **Benchmarks.** Add `testing.B` benchmarks for the request path: location validation, the
  middleware chain, decoding upstream responses, and encoding replies. Run them with
  `-benchmem`, and compare runs with
  [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat) in CI so a regression
  fails a pull request.
- **Go performance work, guided by profiles.** Expose `pprof` on the admin listener and
  optimise what the profiles show, not what looks slow. Typical candidates: fewer allocations
  per request (pooled buffers for JSON encoding, preallocated slices and maps, `strconv`
  instead of `fmt`), [profile-guided optimisation](https://go.dev/doc/pgo) with a
  `default.pgo` taken from production, `GOMEMLIMIT` set from the container memory limit, and
  upstream connection reuse tuned from the measured request rate.
- **Protection against harmful upstream data.** The service already caps upstream bodies at
  1 MiB and checks geocoding results for text length and coordinate range. Add plausibility
  ranges for the conditions (temperature, humidity from 0 to 100, wind speed and direction,
  an observation time that is neither in the future nor stale), require a JSON content type,
  reject text with control or bidirectional-text characters before it is returned or stored,
  count rejected responses in a metric with an alert, and cross-check answers against the
  fallback provider.
