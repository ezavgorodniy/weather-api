---
type: explanation
audience: [reviewers, developers]
---

# ADR 0008: Vendor Swagger UI into the binary

Status: accepted. Supersedes the CDN loading in [ADR 0006](0006-swagger-ui-from-cdn.md); the
`/swagger` paths it set remain.

## Context

ADR 0006 loaded Swagger UI from jsDelivr, accepted for the demonstration with these costs:
the documentation page needed internet access, jsDelivr learned who visited it, and the pins
were not updated automatically. The [build-or-reuse audit](../reuse-audit.md) found no Go
module that embeds a current Swagger UI in a form the page's Content Security Policy allows:
swaggest/swgui serves a page with inline scripts and ships no stylesheet, and swaggo/files
embeds a release two years old.

## Decision

Vendor the official `swagger-ui-dist` release from npm into
`internal/httpapi/static/swagger-ui` and embed it with `go:embed`:

- `scripts/vendor-swagger-ui.sh VERSION` downloads the release and accepts it only if it
  matches the sha512 integrity hash the npm registry publishes. It copies the stylesheet, the
  bundle, and the licence and notice files Apache-2.0 requires.
- The assets are served at `/swagger/assets/v{version}/`, with a year-long immutable cache,
  because a new release gets a new path.
- The page keeps its Subresource Integrity hashes, and a test checks them against the
  embedded files, so the bytes served are the bytes pinned.
- The page's Content Security Policy allows only `'self'`.

## Consequences

- The documentation works offline and no third party sees who reads it.
- The repository and the binary grow by about 2 MB.
- Dependabot cannot see the vendored release. Updating means running the script, copying the
  printed hashes into `internal/httpapi/docs.go`, and changing `swaggerUIVersion`; the tests
  fail until all three agree.
