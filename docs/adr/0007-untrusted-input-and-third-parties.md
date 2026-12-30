---
type: explanation
audience: [reviewers, developers]
---

# ADR 0007: Treat request data as untrusted and share nothing with third parties

Status: accepted. Supersedes the trace propagation in [ADR 0002](0002-instrumentation.md) and
refines the `/health` response in [ADR 0004](0004-health-checks.md).

## Context

A security review before the database phase found that data a client controls reached more
places than the API response. Headers of up to 1 MiB and full paths went into span attributes
and logs. Probe errors, which quote internal URLs, were returned by `/health`. Trace context
and caller baggage were forwarded to Open-Meteo. Invalid UTF-8 and bidirectional-text
controls passed location validation, and the database would reject or truncate such values.
The review and its findings are summarized in the [security reference](../security.md).

## Decision

- Validate at the edge, before any use: a location must be valid UTF-8, 1 to 100 characters,
  free of control characters, bidirectional-text controls, zero-width spaces, and byte order
  marks. Upstream geocoding results are checked for length and coordinate range.
- Bound everything a request can add to telemetry: 16 KiB of headers, 256 bytes per span
  attribute, 256 bytes of logged path.
- Accept a caller's W3C trace context, so traces join up, but ignore caller baggage. Send
  nothing to Open-Meteo: it is a third party that does not take part in the trace.
- Return no internal error text to clients. `/health` reports statuses and probe times only;
  details are logged.
- Do not follow upstream redirects.

## Consequences

- A trace started by a caller continues through the service but ends at the service boundary;
  Open-Meteo calls appear as client spans with no remote counterpart, as before.
- Operators read probe failures in the logs, not from `/health`.
- Some exotic but valid input is rejected, such as a location containing a right-to-left
  override. Real place names, including ones with apostrophes and the zero-width non-joiner,
  pass.
