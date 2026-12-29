# weather-api

A Go HTTP service that returns the current weather for a named location, using the free
[Open-Meteo](https://open-meteo.com/) API. It answers a take-home assessment for a Principal
Infrastructure and Site Reliability Engineer role, so the focus is on what surrounds the vendor
call: observability, failure handling, health checks, and Prometheus metrics. Reviewers and anyone
running the service locally are the audience.

The service currently serves `GET /health` with graceful shutdown on `SIGINT` and `SIGTERM`.
The weather endpoint is not implemented yet.

## Owner

Yevhen Zavhorodnii ([@ezavgorodniy](https://github.com/ezavgorodniy)). Open a GitHub issue for
questions.

## Getting started

You need Go 1.27 or later (`go version`) and, for `make check`,
[golangci-lint](https://golangci-lint.run/) v2.

```shell
make run                          # serves on :8080
curl -s localhost:8080/health     # {"status":"ok"}
make check                        # format, vet, lint, unit tests at 100% coverage, build
```

Settings are environment variables:

| Variable | Default | Meaning |
|---|---|---|
| `HTTP_ADDRESS` | `:8080` | Address the server listens on |
| `HTTP_READ_HEADER_TIMEOUT` | `5s` | Time allowed to read request headers |
| `HTTP_READ_TIMEOUT` | `10s` | Time allowed to read the whole request |
| `HTTP_WRITE_TIMEOUT` | `15s` | Time allowed to write the response |
| `HTTP_IDLE_TIMEOUT` | `60s` | Keep-alive idle limit |
| `SHUTDOWN_TIMEOUT` | `10s` | Grace period for in-flight requests on shutdown |

## Documentation

- [Assignment brief](docs/assignment.md): the task this repository answers.
- [ADR 0001: weather provider](docs/adr/0001-weather-provider.md): why Open-Meteo.
- [Prompt log](docs/prompts.txt): every prompt given to the AI assistant, in order.
- [Project rules](CLAUDE.md): the rules every change follows.
