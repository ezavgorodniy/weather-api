---
type: explanation
audience: [reviewers, developers]
---

# ADR 0010: Implement retries with failsafe-go

Status: accepted. Supersedes the implementation in [ADR 0003](0003-upstream-retries.md); the
retry policy it sets is unchanged.

## Context

ADR 0003 decided which failures are retried, how often, and under which deadlines, and
`internal/retry` implemented it by hand. The [build-or-reuse audit](../reuse-audit.md) found
[failsafe-go](https://github.com/failsafe-go/failsafe-go), which provides retries with backoff
and jitter, per-attempt timeouts, retry listeners, and an `http.RoundTripper` integration
that releases each attempt's context when its body is closed and drains failed bodies through
a limit.

## Decision

Keep `internal/retry` as a thin adapter that configures failsafe-go v0.9.9 to the ADR 0003
policy:

- Only `GET` and `HEAD` requests without a body are retried; others go straight through.
- A retry policy handles transport errors, timeouts, and `500`, `502`, `503`, and `504`, with
  `UPSTREAM_MAX_ATTEMPTS` attempts, exponential backoff from `UPSTREAM_RETRY_BASE_DELAY` to
  `UPSTREAM_RETRY_MAX_DELAY`, and the last failure returned when attempts run out. failsafe's
  HTTP default also retries `429` and honours `Retry-After`; that default is not used.
- A timeout policy inside the retry policy bounds each attempt by `UPSTREAM_ATTEMPT_TIMEOUT`.
  The adapter wraps its `timeout.ErrExceeded` with `context.DeadlineExceeded`, so the
  provider still reports a `504` without knowing about failsafe.
- The retry metric and log line are reported from `OnRetryScheduled`, when a retry is decided
  and before its backoff, as before.

## Consequences

- One behaviour changes: jitter is now plus or minus 50% of each backoff step, where the
  hand-written version chose anywhere from zero to the full step. Retries still spread out,
  and the average delay is the same.
- The retry package is 85 lines instead of 120, and its tests check the policy, not backoff
  arithmetic.
- The policies are built per request, so the retry listener can report which upstream it
  retried. That costs a few small allocations per upstream call.
- failsafe-go's circuit breaker is now available for the TODO item without a new dependency.
- failsafe-go is pre-1.0, so a minor release may change its API; Dependabot proposes updates
  and the tests check the policy.
