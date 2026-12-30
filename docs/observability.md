---
type: reference
audience: [operators, reviewers]
---

# Observability reference

The service exposes Prometheus metrics at `GET /metrics`, writes JSON logs to standard output,
and exports traces over OTLP/HTTP when configured. [ADR 0002](adr/0002-instrumentation.md) explains the choices.

## Metrics

The service exposes these metrics:

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `weather_lookups_total` | counter | `outcome` | Lookups by result |
| `weather_lookup_duration_seconds` | histogram | `outcome` | Lookup time, including upstream calls |
| `http_server_request_duration_seconds` | histogram | `http_route`, `http_request_method`, `http_response_status_code` | Inbound request time |
| `http_client_request_duration_seconds` | histogram | `server_address`, `http_response_status_code`, `error_type` | Time per Open-Meteo call |
| `dependency_up` | gauge | `dependency` | 1 when the dependency's latest status is up, else 0 |
| `weather_cache_lookups_total` | counter | `cache` (`geocoding`, `forecast`), `result` (`hit`, `miss`) | Cache lookups; a miss calls Open-Meteo |
| `weather_lookup_log_entries_total` | counter | `result` (`written`, `failed`, `dropped`) | Lookup responses logged to MySQL; only present when `MYSQL_DSN` is set |
| `db_sql_connection_*` | gauges and counters | `db_system_name` | MySQL connection pool, from otelsql: `open`, `max_open`, `wait`, `wait_duration`, and connections closed by each pool limit |
| `db_client_operation_duration_seconds` | histogram | `db_system_name`, `db_operation_name` | Time per MySQL query, from otelsql |
| `upstream_retries_total` | counter | `server_address`, `reason` | Upstream tries repeated after a transient failure |
| `upstream_calls_total` | counter | `endpoint` (`geocoding`, `forecast`), `purpose`, `outcome` | Calls to Open-Meteo the service made, each counted once after its retries |
| `upstream_call_duration_seconds` | histogram | `endpoint`, `purpose`, `outcome` | Time per call, including retries and backoff |
| `upstream_requests_total` | counter | `server_address`, `purpose`, `result` | HTTP requests sent to Open-Meteo, one per try: what a provider charging per request bills |
| `go_*`, `process_*` | various | | Go runtime and process statistics |
| `target_info` | gauge | `service_name` | Resource attributes |

`reason` is `transport_error`, `attempt_timeout`, or `status_500`, `status_502`, `status_503`,
or `status_504`. On `weather_lookups_total`, `outcome` is one of `success`, `invalid_location`,
`location_not_found`, `upstream_timeout`, `upstream_unavailable`, or `error`.

On the upstream metrics, `purpose` is `lookup` or `health_probe`: probes are counted apart,
because they send requests at a steady rate whatever the traffic. `outcome` on
`upstream_calls_total` says how the call ended:

| `outcome` | Meaning |
|---|---|
| `success` | A usable answer |
| `not_found` | Geocoding found no such place; a valid answer, not an upstream fault |
| `rate_limited` | Status 429; not retried |
| `server_error` | Status 5xx, after every retry failed |
| `client_error` | Status 4xx other than 429: the service sent a request the API rejects |
| `invalid_response` | An unexpected status, a body that does not decode, or values that fail validation |
| `timeout` | Ran out of time, retries included |
| `transport_error` | No response: refused connection, DNS, TLS, or reset |
| `canceled` | Abandoned by the caller, which says nothing about the upstream |
| `error` | Anything else, such as a request that could not be built |

`result` on `upstream_requests_total` uses the same names for one try: `success`,
`rate_limited`, `server_error`, `client_error`, `unexpected_status`, `timeout`,
`transport_error`, or `canceled`.

Useful queries:

```promql
# Lookup error ratio, excluding client mistakes
sum(rate(weather_lookups_total{outcome=~"upstream_.*|error"}[5m]))
  / sum(rate(weather_lookups_total[5m]))

# Cache hit ratio per cache
sum by (cache) (rate(weather_cache_lookups_total{result="hit"}[5m]))
  / sum by (cache) (rate(weather_cache_lookups_total[5m]))

# Lookup log entries that did not reach the database
sum by (result) (rate(weather_lookup_log_entries_total{result=~"failed|dropped"}[5m]))

# p95 latency per upstream host
histogram_quantile(0.95,
  sum by (le, server_address) (rate(http_client_request_duration_seconds_bucket[5m])))

# Upstream error ratio per endpoint: calls that failed for the upstream's reasons
sum by (endpoint) (rate(upstream_calls_total{purpose="lookup",
    outcome!~"success|not_found|canceled"}[5m]))
  / sum by (endpoint) (rate(upstream_calls_total{purpose="lookup"}[5m]))

# Which upstream failures are most common over the last day
topk(5, sum by (endpoint, outcome) (increase(upstream_calls_total{
    outcome!~"success|not_found"}[1d])))

# Share of calls that needed at least one retry, and requests sent per call
sum(rate(upstream_retries_total[5m])) / sum(rate(upstream_calls_total{purpose="lookup"}[5m]))
sum(rate(upstream_requests_total{purpose="lookup"}[5m]))
  / sum(rate(upstream_calls_total{purpose="lookup"}[5m]))

# Requests sent per day, lookups and probes: the billable volume
sum by (purpose) (increase(upstream_requests_total[1d]))
```

The retry ratio counts retries, not calls retried, so a call retried twice counts twice; at
the default of three tries it stays close to the share of calls retried. Requests per call is
the cost of retries: 1.0 means none were needed. With the default 60-second probe interval,
health probes send about 2,900 requests a day whatever the traffic, and the cache keeps lookup
requests well below one per lookup.

## Traces

Set `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, such as `http://localhost:4318/v1/traces`, to export
spans. Other `OTEL_EXPORTER_OTLP_*` variables, such as headers, are honored. A lookup produces:

- `GET /weather/{location}`: the server span.
- `weather.Lookup`: the domain operation, with `outcome` and the location query.
- A `GET` client span per try of the geocoding and forecast calls. A retried call has one
  span per try. No trace context is sent to Open-Meteo, which does not take part in the trace.

With `MYSQL_DSN` set, each database query is a client span from otelsql. A lookup log write
joins the trace of the request it records, as a child of the server span: its spans start
after the response is sent, so a trace view shows them after the request's own spans, outside
the time the client waited. Startup queries, such as migrations, have traces of their own.

The service continues a caller's W3C `traceparent` but ignores `baggage`. Span attribute values
are truncated to 256 bytes.

## Logs

Logs are JSON lines on standard output, at `LOG_LEVEL` (`debug`, `info`, `warn`, or `error`;
default `info`) and above. Every line logged during a request carries `trace_id`, `span_id`,
and `request_id`, so one request can be followed across log lines and into its trace.

`request_id` is the caller's `X-Request-ID` header when it is 1 to 128 characters of letters,
digits, `-`, `_`, or `.`; otherwise it is the trace ID. It is returned in the `X-Request-ID`
response header.

| Message | Level | Fields |
|---|---|---|
| `request` | `info`, or `error` for 5xx | `method`, `path`, `route`, `status`, `duration_ms`, `upstream_calls`, `upstream_duration_ms` |
| `upstream request` | `info`, or `warn` for 5xx | `method`, `host`, `path`, `status`, `duration_ms` |
| `upstream request failed` | `warn` | `method`, `host`, `path`, `duration_ms`, `error` |
| `dependency health changed` | `warn` when down, else `info` | `dependency`, `from`, `to`, `error` |
| `retrying upstream request` | `info` | `host`, `path`, `next_attempt`, `reason` |
| `weather lookup failed` | `warn` | `location`, `outcome`, `error`: the provider's own error text |
| `lookup log written` | `info` | `request_id`, `duration_ms`: the insert query, `queue_wait_ms`: time queued before it |
| `lookup log write failed` | `warn` | `request_id`, `duration_ms`, `queue_wait_ms`, `error` |
| `lookup log entries lost at shutdown` | `warn` | `error`: entries still queued when the shutdown timeout ended |
| `lookup log database close failed` | `warn` | `error` |
| `handler panicked` | `error` | `panic`, `stack` |
| `response failed` | `error` | `error`: why a response could not be produced |
| `request rejected` | `info` | `error`: why the request parameters could not be decoded |
| `listening`, `stopped` | `info` | `address` |
| `running with database; lookups are recorded` | `info` | `database_address`, `database_name`, `migrated`; never the DSN, which holds a password |
| `running without database; lookups are not recorded` | `warn` | `reason`: `MYSQL_DSN is unset` |
| `database unavailable; not starting` | `error` | `database_address`, `database_name`, `error`; the service then exits with status 1 |

net/http's own errors, such as malformed connections, are logged at `warn` with the message
net/http gives them. Requests to `/livez`, `/health`, `/ready`, and `/metrics` are not logged. Upstream query
strings are left out of logs, and the access log truncates paths longer than 256 bytes.

### Where a request's time goes

`trace_id` is the correlation ID. It is the W3C Trace Context ID, the one OpenTelemetry uses,
so the same value finds a request's log lines and its trace. For a lookup, the lines with one
`trace_id` are:

```json
{"msg":"upstream request","host":"geocoding-api.open-meteo.com","duration_ms":182.4,"trace_id":"7004c2…"}
{"msg":"upstream request","host":"api.open-meteo.com","duration_ms":121.7,"trace_id":"7004c2…"}
{"msg":"request","route":"GET /weather/{location}","duration_ms":320.9,"upstream_calls":2,"upstream_duration_ms":304.1,"trace_id":"7004c2…"}
{"msg":"lookup log written","duration_ms":4.2,"queue_wait_ms":0.3,"trace_id":"7004c2…"}
```

- `duration_ms` on `request` is what the client waited. `upstream_duration_ms` is the part of it
  spent in Open-Meteo calls, summed over every try; the rest is the service itself, plus any
  retry backoff. A cached answer shows `upstream_calls` of 0.
- The MySQL write is not part of what the client waited: it runs from a queue after the
  response is sent, so a slow database never slows a lookup. Its own line gives the insert's
  `duration_ms`, and `queue_wait_ms` shows a backlog building up.
- A request that waited for an identical lookup already in flight shares its upstream calls,
  which are counted on the request that made them.

The trace shows the same breakdown as spans, with their nesting, when trace export is on.

## Health

The service exposes three probe endpoints, with the reasons in
[ADR 0004](adr/0004-health-checks.md). They and `/metrics` are on the API's listener, or on
`ADMIN_HTTP_ADDRESS` alone when that is set:

| Endpoint | Checks | Use it for |
|---|---|---|
| `GET /livez` | The process serves HTTP | Docker `HEALTHCHECK`, Kubernetes liveness |
| `GET /health` | Both Open-Meteo endpoints, probed in the background | Dashboards, uptime monitors |
| `GET /ready` | Not draining for shutdown, and `/health` is up | Load balancers, Kubernetes readiness |

Probe settings:

| Variable | Default | Meaning |
|---|---|---|
| `HEALTH_CHECK_INTERVAL` | `60s` | Time between probe rounds |
| `HEALTH_CHECK_TIMEOUT` | `5s` | Limit for each probe; at most the interval |
| `HEALTH_CHECK_FAILURE_THRESHOLD` | `2` | Consecutive failures before a dependency is down (1 to 10) |

`/health` returns each dependency's status and probe time, not the probe error, which names
internal addresses. Each status change is logged as `dependency health changed`, with the
error, at `warn` when a dependency goes down and `info` when it comes back.
