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
`SIGTERM`.

## Owner

Yevhen Zavhorodnii ([@ezavgorodniy](https://github.com/ezavgorodniy)). Open a GitHub issue for
questions.

## Getting started

You need Go 1.27 or later (`go version`) and, for `make check`,
[golangci-lint](https://golangci-lint.run/) v2.

```shell
make run                               # serves on :8080
curl -s localhost:8080/weather/London  # current weather as JSON
curl -s localhost:8080/health          # Open-Meteo health, probed in the background
curl -s localhost:8080/metrics         # Prometheus metrics
open http://localhost:8080/swagger     # Swagger UI for the API
make check                             # generated-code check, format, vet, lint, 100% unit coverage, build
make generate                          # regenerate the server after editing api/openapi.yaml
make e2e                               # end-to-end suite against a stub Open-Meteo
make e2e-live                          # end-to-end suite against the real Open-Meteo
```

To run it in a container instead, with Docker:

```shell
make docker-run                        # builds weather-api:local and serves on :8080
make e2e-docker                        # end-to-end suite against the container image
```

[CI](.github/workflows/ci.yml) runs lint, the unit tests with the coverage gate, and the
end-to-end suite against both the binary and the image on every push and pull request. A
nightly run also tests against the real Open-Meteo.

The image is a static binary on distroless, about 21 MB, running as a non-root user. Its
`HEALTHCHECK` runs `weather-api healthcheck`, which probes `/livez`.

Settings are environment variables:

| Variable | Default | Meaning |
|---|---|---|
| `HTTP_ADDRESS` | `:8080` | Address the server listens on |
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
| `LOG_LEVEL` | `info` | Minimum log level: `debug`, `info`, `warn`, or `error` |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | unset | OTLP/HTTP traces URL; unset disables trace export |

## Documentation

- [Assignment brief](docs/assignment.md): the task this repository answers.
- [API reference](api/openapi.yaml): the OpenAPI specification. With the service running, browse
  it at <http://localhost:8080/swagger/>; the document itself is at `/swagger/v1/openapi.yaml`.
- [Observability reference](docs/observability.md): metrics, logs, traces, and health endpoints.
- [ADR 0001: weather provider](docs/adr/0001-weather-provider.md): why Open-Meteo.
- [ADR 0002: instrumentation](docs/adr/0002-instrumentation.md): why OpenTelemetry with a Prometheus exporter.
- [ADR 0003: upstream retries](docs/adr/0003-upstream-retries.md): which failures are retried, and how often.
- [ADR 0004: health checks](docs/adr/0004-health-checks.md): what `/livez`, `/health`, and `/ready` each check.
- [ADR 0005: OpenAPI spec-first](docs/adr/0005-openapi-spec-first.md): why the server is generated from the spec.
- [ADR 0006: Swagger UI from a CDN](docs/adr/0006-swagger-ui-from-cdn.md): the `/swagger` paths, and the CDN dependency accepted for the demonstration.
- [Prompt log](docs/prompts.md): every prompt given to the AI assistant, in order.
- [Project rules](CLAUDE.md): the rules every change follows.
