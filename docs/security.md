---
type: reference
audience: [reviewers, developers, operators]
---

# Security reference

Data from a request, and from Open-Meteo, is untrusted. This page lists the controls that
enforce that, the risks that remain open, and the rules the database phase must follow. The
reasoning behind the main decisions is in
[ADR 0007](adr/0007-untrusted-input-and-third-parties.md).

## How the code is checked

The code is checked in these ways:

- `make check`, run in CI on every push: `govulncheck` for known vulnerabilities in reachable
  code, and golangci-lint with `gosec`, `staticcheck`, `errorlint`, `bodyclose`, and `noctx`.
- Dependabot proposes updates for Go modules, base image digests, and GitHub Action SHAs.
- CI scans the container image with Trivy, failing on high or critical vulnerabilities that
  have a fix, and publishes a CycloneDX SBOM as a build artifact.
- A line-by-line review of injection, SSRF, denial of service, information disclosure, supply
  chain, container, and CI risks. Its findings are fixed or listed under open risks below.
- The Swagger UI Content Security Policy is checked in headless Chrome: the page renders with
  no violations, and a stricter policy makes it fail with a logged violation.
- Vendored Swagger UI is accepted only if the npm tarball matches the registry's integrity
  hash, and a test checks the embedded files against the hashes the page pins.

## Controls

| Threat | Control | Where |
|---|---|---|
| SQL, query, or log injection through the location | Validated at the edge: valid UTF-8, 1 to 100 characters, no control or bidirectional-text characters. Sent upstream only through `url.Values` encoding | `internal/weather/service.go`, `internal/provider/openmeteo` |
| Log forging | JSON logs escape every value; `X-Request-ID` is reused only if it is 1 to 128 of `[A-Za-z0-9._-]` | `internal/observability/logging.go` |
| Header injection | Go rejects CR and LF in header values; the only echoed header is the validated request ID | `internal/observability/logging.go` |
| SSRF | Upstream hosts come only from configuration, which must be `http` or `https` with a host; redirects are not followed | `internal/config`, `internal/app/run.go` |
| Hostile or broken upstream responses | Bodies capped at 1 MiB; geocoding results checked for length and coordinate range; retries drain at most 64 KiB | `internal/provider/openmeteo`, `internal/retry` |
| Memory exhaustion through the cache | The cache holds at most `CACHE_MAX_ENTRIES` entries and evicts the least used, however many distinct places are requested | `internal/cache` |
| Memory exhaustion through telemetry | Headers capped at 16 KiB, span attributes at 256 bytes, logged paths at 256 bytes; metric labels are fixed sets or route patterns | `internal/app/server.go`, `internal/observability` |
| Slow clients | Read-header, read, write, and idle timeouts on the server | `internal/app/server.go` |
| Internal details in responses | Fixed error messages; `/health` returns statuses only; stack traces are logged, not returned | `internal/httpapi` |
| A panic corrupting a response | Before the response starts, the client gets a JSON 500; after it starts, the connection is aborted rather than a partial body completed | `internal/httpapi/recover.go` |
| Data sent to third parties | No trace context or baggage sent to Open-Meteo; Swagger UI is served from the binary, so the documentation page contacts no third party | `internal/observability/telemetry.go`, `internal/httpapi/headers.go` |
| Browser attacks on the documentation page | `html/template` escaping, a CSP allowing only this origin and no inline scripts, vendored assets checked against Subresource Integrity hashes, `nosniff`, `frame-ancestors 'none'` | `internal/httpapi/docs.go`, `internal/httpapi/headers.go` |
| Container compromise | Static binary on distroless, non-root user, base images pinned by digest, allowlisted build context; run with a read-only root filesystem, no capabilities, and `no-new-privileges` | `Dockerfile`, `.dockerignore`, `Makefile` |
| CI compromise | Read-only token not persisted, actions pinned to SHAs, `pull_request` rather than `pull_request_target` | `.github/workflows/ci.yml` |

## Open risks

These risks are known and not yet fixed:

| Risk | Why it is open | Tracked in |
|---|---|---|
| A client can still spend the Open-Meteo quota by asking for many distinct places: each new name costs one geocoding call, and when the vendor starts refusing, health probes fail and every replica becomes unready | Caching now answers repeated places and repeated unknown names without upstream calls, and the cache is bounded; client rate limiting belongs at the edge, in the gateway or ingress | [README TODO](../README.md#todo) |
| By default `/metrics` and the probes share the API's listener, exposing the Go version, upstream hosts, and dependency state | Reviewers expect `/metrics` on the API port. Setting `ADMIN_HTTP_ADDRESS` moves them to a separate listener; do so in production and keep that port private | [README configuration](../README.md#getting-started) |

## Rules for the database phase

Request and response data will be written to MySQL or Postgres. These rules apply:

- Use bound parameters only, through `database/sql` placeholders or the driver's equivalent.
  Never build SQL with `fmt.Sprintf` or string concatenation. Valid locations contain
  apostrophes, such as `O'Fallon`, so escaping or character filtering is not a substitute.
- Store the route pattern, not the raw path, and cap every text value to its column size
  before the insert.
- Use `utf8mb4` with `STRICT_ALL_TABLES` on MySQL, so a bad value fails loudly instead of
  being truncated.
- Do not treat `X-Request-ID`, `X-Forwarded-For`, or the user agent as trustworthy: clients
  choose them. Never use the request ID as a primary or unique key.
- Write through a bounded, asynchronous queue, so a slow database neither adds request
  latency nor grows memory without limit.
- Connect as a user that can only insert into the log tables, with credentials from the
  environment or a secret store, never in a URL that could reach a log or an error message.
- Decide a retention period: the location a user asked for can be personal data.
