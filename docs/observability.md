---
type: reference
audience: [operators, reviewers]
---

# Observability reference

The service exposes Prometheus metrics at `GET /metrics` and exports traces over OTLP/HTTP when
configured. [ADR 0002](adr/0002-instrumentation.md) explains the choices.

## Metrics

The service exposes these metrics:

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `weather_lookups_total` | counter | `outcome` | Lookups by result |
| `weather_lookup_duration_seconds` | histogram | `outcome` | Lookup time, including upstream calls |
| `http_server_request_duration_seconds` | histogram | `http_route`, `http_request_method`, `http_response_status_code` | Inbound request time |
| `http_client_request_duration_seconds` | histogram | `server_address`, `http_response_status_code`, `error_type` | Time per Open-Meteo call |
| `go_*`, `process_*` | various | | Go runtime and process statistics |
| `target_info` | gauge | `service_name` | Resource attributes |

`outcome` is one of `success`, `invalid_location`, `location_not_found`, `upstream_timeout`,
`upstream_unavailable`, or `error`.

Useful queries:

```promql
# Lookup error ratio, excluding client mistakes
sum(rate(weather_lookups_total{outcome=~"upstream_.*|error"}[5m]))
  / sum(rate(weather_lookups_total[5m]))

# p95 latency per upstream host
histogram_quantile(0.95,
  sum by (le, server_address) (rate(http_client_request_duration_seconds_bucket[5m])))
```

## Traces

Set `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, such as `http://localhost:4318/v1/traces`, to export
spans. Other `OTEL_EXPORTER_OTLP_*` variables, such as headers, are honored. A lookup produces:

- `GET /weather/{location}`: the server span.
- `weather.Lookup`: the domain operation, with `outcome` and the location query.
- Two `GET` client spans: the geocoding and forecast calls, which carry `traceparent` upstream.

## Health

`GET /health` is liveness and always returns `200` while the process runs. `GET /ready` is
readiness and returns `503` with `{"status":"draining"}` once shutdown begins.
