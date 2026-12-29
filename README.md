# weather-api

A Go HTTP service that returns the current weather for a named location, using the free
[Open-Meteo](https://open-meteo.com/) API. It answers a take-home assessment for a Principal
Infrastructure and Site Reliability Engineer role, so the focus is on what surrounds the vendor
call: observability, failure handling, health checks, and Prometheus metrics. Reviewers and anyone
running the service locally are the audience.

The repository is at its first step: project rules and documentation exist, and the Go service
does not yet.

## Owner

Yevhen Zavhorodnii ([@ezavgorodniy](https://github.com/ezavgorodniy)). Open a GitHub issue for
questions.

## Getting started

You need Go 1.27 or later (`go version`). Run instructions arrive with the first Go code.

## Documentation

- [Assignment brief](docs/assignment.md): the task this repository answers.
- [Prompt log](docs/prompts.txt): every prompt given to the AI assistant, in order.
- [Project rules](CLAUDE.md): the rules every change follows.
