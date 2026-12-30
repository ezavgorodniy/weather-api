---
type: explanation
audience: [reviewers, developers]
---

# ADR 0009: Keep the hand-written dependency health checker

Status: accepted

## Context

`internal/health` probes both Open-Meteo endpoints in the background and serves the latest
results to `/health`, `/ready`, and the `dependency_up` metric
([ADR 0004](0004-health-checks.md)). The [build-or-reuse audit](../reuse-audit.md) found one
library that covers the same ground:
[alexliesenfeld/health](https://github.com/alexliesenfeld/health), with 833 stars, an MIT
licence, and only testify as a dependency. It supports periodic checks, a consecutive-failure
threshold (`MaxContiguousFails`), status listeners, and per-check timeouts, which are every
feature the service uses.

Against adopting it:

- Its latest release, v0.8.1, is from 2025-06-21, 18 months before this decision, and it has
  not reached 1.0.
- The hand-written checker is 115 lines with no dependencies and full test coverage.
- The service would still need code to map the library's check states to `health.Report`,
  which the generated `/health` handler, readiness, and the metric consume, so the net saving
  is smaller than the checker's size.

## Decision

Keep `internal/health`. Revisit when any of these happens:

- alexliesenfeld/health publishes a new release or reaches 1.0.
- The service needs what the library adds, such as `MaxTimeInError` or check interceptors,
  or more than a few checks.
- The hand-written checker needs a fix that the library already has.

## Consequences

- The service maintains the checker itself, and its tests stay part of the coverage gate.
- No new dependency, and no adapter between two health models.
