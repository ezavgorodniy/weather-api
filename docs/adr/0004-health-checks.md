---
type: explanation
audience: [reviewers, operators, developers]
---

# ADR 0004: Health includes Open-Meteo; liveness stays process-only

Status: accepted. Supersedes the health paragraph of [ADR 0002](0002-instrumentation.md). The `/health` response is refined by [ADR 0007](0007-untrusted-input-and-third-parties.md).

## Context

The service cannot answer a lookup without Open-Meteo, so a `/health` that reports healthy
while Open-Meteo is unreachable misleads operators and load balancers. ADR 0002 kept
`/health` process-only.

Orchestrators act differently on the two kinds of probe. A failed readiness probe takes a
replica out of the load balancer; a failed liveness probe restarts it. Restarting every
replica because a vendor is down fixes nothing and adds cold starts to the outage.

## Decision

- `GET /health` reports each Open-Meteo endpoint, geocoding and forecast, and returns `503`
  unless both are up.
- `GET /ready` returns `503` while the service is draining for shutdown or while `/health`
  is not up.
- `GET /livez` checks only that the process serves HTTP. Docker `HEALTHCHECK` and
  Kubernetes liveness probes use it.

Dependency probes run in the background, every `HEALTH_CHECK_INTERVAL` (default 60 s), with
`HEALTH_CHECK_TIMEOUT` (5 s) each, and the endpoints serve the latest result. So:

- `/health` answers instantly and cannot be used to load Open-Meteo.
- Probing both endpoints once a minute costs about 2,900 calls a day, inside the free tier's
  10,000. A 15 s interval would use more than the whole allowance.
- A dependency is marked down after `HEALTH_CHECK_FAILURE_THRESHOLD` (2) consecutive failed
  probes and up after one success, so one dropped probe does not pull every replica out of
  rotation.
- Before the first probe finishes, status is `unknown`, and `/health` and `/ready` return
  `503`.

Probes use a separate client without retries, so health shows what Open-Meteo is doing
rather than what retries hide.

## Consequences

- When Open-Meteo is down, every replica becomes unready together. Behind a load balancer
  that means callers get the balancer's `503` instead of the service's `502`; either way no
  lookup succeeds.
- An outage is reported within about two probe intervals, two minutes by default.
- `dependency_up{dependency}` exposes the probe results as a metric, and every status change
  is logged as `dependency health changed`.
