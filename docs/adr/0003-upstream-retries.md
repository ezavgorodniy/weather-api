---
type: explanation
audience: [reviewers, developers]
---

# ADR 0003: Retry transient upstream failures with backoff

Status: accepted. The implementation is superseded by [ADR 0010](0010-retries-with-failsafe-go.md); the policy stands.

## Context

Open-Meteo, like any public API, sometimes resets a connection or answers `503` for a moment.
Without retries every such blip becomes a `502` for the caller, although a second try a
fraction of a second later would usually succeed. Retries also add load to a struggling
upstream, so they need firm bounds.

## Decision

Retry in an `http.RoundTripper` decorator (`internal/retry`) that wraps the instrumented
transport:

- Retry only `GET` and `HEAD` requests without a body, which are safe to send twice.
- Retry only transient failures: transport errors, an attempt timing out, and `500`, `502`,
  `503`, or `504`. A `4xx` is the request's fault and is returned at once. `429` is not
  retried: backing off on the vendor's request is rate limiting, which is out of scope for
  now.
- Try at most `UPSTREAM_MAX_ATTEMPTS` times (default 3, capped at 10). Wait an exponential
  backoff with full jitter between tries: a random delay up to `UPSTREAM_RETRY_BASE_DELAY`
  (100 ms) doubled per retry, capped at `UPSTREAM_RETRY_MAX_DELAY` (1 s). Jitter keeps
  clients that failed together from retrying together.
- Bound each try with `UPSTREAM_ATTEMPT_TIMEOUT` (2 s), so one hung connection does not use
  the whole budget, and the whole call, retries included, with `UPSTREAM_TIMEOUT` (5 s).
  Configuration rejects an attempt timeout above the call timeout, and two call budgets (a
  lookup makes two calls) that do not fit inside `HTTP_WRITE_TIMEOUT`.
- Stop retrying as soon as the caller's context ends.

Because retry sits outside the OpenTelemetry transport, every attempt has its own client span,
metric sample, and log line. `upstream_retries_total{server_address, reason}` counts retries,
and each one is logged as `retrying upstream request`.

## Consequences

- A single transient failure costs the caller about 100 ms more instead of an error.
- A full outage costs up to three tries per call before the `502`, which is bounded by the
  call budget.
- Retries multiply upstream load by up to `UPSTREAM_MAX_ATTEMPTS` during an outage. A circuit
  breaker would stop that and is a candidate for later.
