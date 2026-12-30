# CLAUDE.md — weather-api

Project rules for AI-assisted work in this repository. These are binding for every change.

## What this is

A take-home assessment: a production-ready Go HTTP service that looks up current weather from a
third-party API ([Open-Meteo](https://open-meteo.com/), no API key) and demonstrates observability,
failure handling, and operational practice. The assignment text is in `docs/assignment.md`.

## Rules

1. **Go only.** The service, tests, and tooling helpers are written in Go. Shell is allowed only for
   thin scripts under `scripts/`.
2. **Log every prompt.** Append each user prompt verbatim to `docs/prompts.md` as a numbered,
   dated `##` section with the prompt in a blockquote, followed by a table of answers to any
   clarifying questions. Commit it with the step it triggered.
3. **This file holds the rules.** When the user adds or changes a rule, update this file in the same
   step.
4. **Use the skills.** Before writing or reviewing Go, invoke `tm:coding-standards` (Go) and follow it;
   cite the section applied when it drives a decision. Use `tm:documentation-writer` for README and
   `docs/`, and `tm:describing-changes` for commit messages.
5. **Commit every step.** One commit per step, ending with
   `Co-Authored-By: Claude Code <noreply@anthropic.com>`. Commit only; push when the user asks.
6. **Weather API.** The domain is weather lookup via Open-Meteo (geocoding + forecast APIs).
7. **100% unit-test coverage and SOLID.** `scripts/coverage.sh` fails below 100.0% for
   `./internal/...` and `./api/...`. Keep interfaces small and defined by the consumer, inject
   dependencies through constructors, and use no package-level mutable state (logger, metrics
   registry, HTTP client are all injected). Three exclusions: `cmd/weather-api/main.go`, a shim
   that calls `app.Run` and `os.Exit`, and the generated `internal/httpapi/openapi`
   (oapi-codegen) and `internal/lookuplog/sqlcdb` (sqlc).
8. **No extra features yet.** Throttling and rate limiting stay out of the service: they
   belong at the edge, in the gateway, ingress, or WAF, so the service stays focused on
   fetching weather. Add other features only when the user asks for them.
9. **Always working.** Every commit builds, passes `make check`, and runs.
10. **CI.** `.github/workflows/ci.yml` runs lint (including the generated-code check), unit
    tests with the coverage gate, and the e2e suite against the binary and the container image
    on every push and pull request; the live Open-Meteo suite runs nightly and on demand. Pin
    actions to commit SHAs.
11. **API changes start in the spec.** Edit `api/openapi.yaml`, run `make generate`, then
    change the handler. Never edit `*.gen.go` by hand.
12. **E2E tests.** `scripts/e2e.sh` runs the black-box suite in `test/e2e` against a stub
    upstream (hermetic) or the real Open-Meteo (`E2E_LIVE=1`), and against the binary or the
    image (`E2E_TARGET=docker`). It validates responses against `api/openapi.yaml`. CI runs
    the same script.

13. **Untrusted input.** Request data and upstream responses are untrusted. Validate at the
    edge, bound anything a request can put into logs or telemetry, and never return internal
    error text. Database access uses bound parameters only; follow the rules in
    `docs/security.md` before adding any storage.

14. **Reuse before building.** Before implementing any component, look for who has solved the
    problem already: the Go standard library, `golang.org/x`, the vendor's SDK, then
    established libraries. Compare maintenance, licence, dependencies, and fit with these
    rules (bounded input, typed errors, injectable dependencies, instrumentation), and build
    only when nothing fits. Record the candidates and the decision in `docs/reuse-audit.md`.

## Skills setup (local only)

The `tm` plugin comes from an internal marketplace and is enabled in
`.claude/settings.local.json`, which is gitignored. Do not copy internal standards text into this
public repository.

`.claude/settings.local.json`:

```json
{
  "enabledPlugins": {
    "tm@tm-marketplace": true
  }
}
```

Without the plugin, follow [Effective Go](https://go.dev/doc/effective_go) and
[Go Code Review Comments](https://go.dev/wiki/CodeReviewComments) instead.

## Commands

- `make check`: generated-code check, gofmt check, `go vet`, golangci-lint, unit tests with the
  100% coverage gate, build.
- `make generate`: regenerate `internal/httpapi/openapi` from `api/openapi.yaml`, and
  `internal/lookuplog/sqlcdb` from the migrations and queries in `internal/lookuplog`.
- `scripts/vendor-swagger-ui.sh VERSION`: replace the vendored Swagger UI; then update
  `swaggerUIVersion` and the hashes in `internal/httpapi/docs.go`.
- `make run`: run locally on `:8080`.
- `make cover`: coverage gate only (`scripts/coverage.sh`), unit and integration tests. It
  needs Docker, because the integration tests start MySQL through testcontainers.
- `make run-mysql`: start the local MySQL and run the service logging lookups to it;
  `make mysql-lookups` shows them, `make mysql-down` removes the database.
- `make e2e` / `make e2e-live`: end-to-end suite against the stub or the real Open-Meteo.
- `make docker-build` / `make docker-run` / `make e2e-docker`: build, run, and end-to-end test
  the container image.
