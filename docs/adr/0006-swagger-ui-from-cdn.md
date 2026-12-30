---
type: explanation
audience: [reviewers, developers]
---

# ADR 0006: Serve Swagger UI under /swagger, loading its assets from a CDN

Status: accepted for the demonstration. Supersedes the documentation paths in
[ADR 0005](0005-openapi-spec-first.md). The CDN loading is superseded by
[ADR 0008](0008-vendored-swagger-ui.md); the paths remain.

## Context

ADR 0005 serves the OpenAPI document and a Swagger UI page, at `/openapi.yaml` and `/docs`.
`/docs` is a FastAPI convention. The tools readers are likely to know, Swashbuckle in .NET
and swaggo in Go, serve the UI under `/swagger/` and the document beside it.

Swagger UI is a JavaScript application, about 1.8 MB of script and 206 KB of CSS in
swagger-ui-dist 5.36.0. The page can load those files from a public CDN, or the service can
ship them.

## Decision

Serve the documentation under `/swagger`:

| Path | Content |
|---|---|
| `GET /swagger/`, `GET /swagger/index.html` | Swagger UI |
| `GET /swagger` | `301` to `/swagger/` |
| `GET /swagger/v1/openapi.yaml` | The OpenAPI document |
| `GET /swagger/swagger-initializer.js` | The script that starts Swagger UI |

Load Swagger UI from jsDelivr, pinned to swagger-ui-dist 5.36.0. This is accepted for the
demonstration because it keeps 2 MB of third-party files out of the repository and the
binary. Its risks are contained as follows:

- Each asset carries a Subresource Integrity hash, checked against both jsDelivr and unpkg
  when pinned, so a browser refuses a file that differs from the reviewed release.
- The page's Content Security Policy allows scripts and styles only from this origin and
  `https://cdn.jsdelivr.net`, and forbids inline scripts, so the initializer is a served file.
- `Referrer-Policy: no-referrer` stops the page's address going to the CDN.

## Consequences

- The documentation page needs internet access in the browser. The API, the document at
  `/swagger/v1/openapi.yaml`, and every other endpoint do not.
- jsDelivr learns the IP address and user agent of each documentation visitor, and the page
  is unavailable when jsDelivr is.
- If jsDelivr ever serves different bytes, the page fails closed: Swagger UI does not load.
- Dependabot does not update CDN pins. Moving to a new release means changing the version
  and both hashes in `internal/httpapi/docs.go`.

## Alternatives for production

- Vendor swagger-ui-dist into the repository and serve it with `go:embed`. The service is then
  self-contained and the CDN dependency disappears, at the cost of the files above in the
  repository and about 2 MB in the binary.
- Depend on a Go module that embeds the assets, such as
  [swaggo/files](https://github.com/swaggo/files). Dependabot then updates them, but the
  module becomes the party to trust.
- Serve no UI in production and publish the document only, for teams that browse it in their
  own tools.
