---
type: explanation
audience: [reviewers, developers]
---

# ADR 0005: Define the API in OpenAPI and generate the server from it

Status: accepted. The documentation paths are superseded by [ADR 0006](0006-swagger-ui-from-cdn.md).

## Context

Hand-written API documentation goes stale as soon as a handler changes and nobody edits the
page. Readers of this API include people integrating with it and the people changing it, and
both need documentation they can trust and try.

Three approaches are common in Go:

| Approach | Tool | Can the documentation drift from the code? |
|---|---|---|
| Comment annotations generate the spec | [swaggo/swag](https://github.com/swaggo/swag) | Yes: annotations are comments the compiler does not check |
| Go types generate the spec | [huma](https://huma.rocks/) | No, but handlers are rewritten for huma's framework |
| The spec generates the server interface | [oapi-codegen](https://github.com/oapi-codegen/oapi-codegen) | No: handlers that disagree with the spec do not compile |

## Decision

Make `api/openapi.yaml` (OpenAPI 3.0.3) the source of truth and generate the server with
oapi-codegen v2.9, pinned as a Go tool in `go.mod`:

- `make generate` writes `internal/httpapi/openapi/openapi.gen.go`: the models, a `net/http`
  router for Go 1.22 `ServeMux` patterns, and a strict server interface. In the strict
  interface each operation returns a typed object per declared status, such as
  `GetWeather504JSONResponse`, so removing a status from the spec breaks the build.
- `make check` regenerates and fails if the committed code differs from the spec.
- The end-to-end suite validates every response from a specified operation against the spec
  with [kin-openapi](https://github.com/getkin/kin-openapi), including undeclared status
  codes. That covers what the types cannot, such as a field documented as required but sent
  empty.
- The service serves the spec at `GET /openapi.yaml` and Swagger UI at `GET /docs`. The UI is
  loaded from jsDelivr, pinned to swagger-ui-dist 5.36.0 with Subresource Integrity hashes.
- `/metrics` stays outside the spec: it is Prometheus's own format, served by `promhttp`.

## Consequences

- An API change starts in `api/openapi.yaml`, then `make generate`, then the handler.
- Generated code is excluded from the 100% coverage gate; its behavior is exercised through
  the handler tests and the end-to-end suite.
- `/docs` needs internet access in the browser to load Swagger UI. The API itself does not.
