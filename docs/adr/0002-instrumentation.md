---
type: explanation
audience: [reviewers, developers]
---

# ADR 0002: Instrument with OpenTelemetry, expose metrics for Prometheus

Status: accepted. The health paragraph is superseded by [ADR 0004](0004-health-checks.md), and trace propagation to Open-Meteo by [ADR 0007](0007-untrusted-input-and-third-parties.md).

## Context

Reviewers scrape `/metrics`, so the service must expose Prometheus-compatible metrics. It also
needs latency and error signals for its own endpoint and for each upstream call, and a way to
follow one request across the service and Open-Meteo.

Two approaches are common in Go services:

- Instrument directly with [prometheus/client_golang](https://github.com/prometheus/client_golang):
  hand-written histograms and counters, metrics only.
- Instrument with the [OpenTelemetry](https://opentelemetry.io/docs/languages/go/) API and
  export metrics through the
  [Prometheus exporter](https://pkg.go.dev/go.opentelemetry.io/otel/exporters/prometheus):
  metrics and traces from one instrumentation, with names and labels from the HTTP semantic
  conventions.

## Decision

Use OpenTelemetry (`go.opentelemetry.io/otel` v1.48, `otelhttp` v0.73):

- `otelhttp.NewHandler` with `WithRouteTracking` and `RouteMiddleware` around the `ServeMux`
  records `http.server.request.duration` labelled with the route pattern, such as
  `/weather/{location}`. Unmatched paths get no route label, so arbitrary URLs cannot grow
  label cardinality. `/health`, `/ready`, and `/metrics` are filtered out.
- `otelhttp.NewTransport` on the upstream client records `http.client.request.duration` by
  `server.address`, which separates geocoding from forecast latency, and injects the W3C
  `traceparent` header.
- A decorator around the weather service records `weather.lookups` and
  `weather.lookup.duration` by outcome (`success`, `location_not_found`, `upstream_timeout`,
  and so on), and opens a `weather.Lookup` span.
- The Prometheus exporter writes to a dedicated registry, alongside the Go runtime and process
  collectors, served by `promhttp` at `/metrics`.
- Traces are exported over OTLP/HTTP only when `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is set.
  Without it spans are still created, so trace IDs exist for log correlation.

Liveness (`/health`) checks nothing external. Readiness (`/ready`) returns `503` once shutdown
starts, so a load balancer stops routing new requests while in-flight ones finish.

## Consequences

- Metric names follow the OpenTelemetry semantic conventions after Prometheus translation, for
  example `http_server_request_duration_seconds`, rather than names chosen by hand.
- Moving to an OTLP metrics pipeline later means adding a reader, not re-instrumenting.
- The dependency tree is larger than with `client_golang` alone.
- Probe and scrape requests do not appear in HTTP metrics or traces.
