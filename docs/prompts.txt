Prompt log for the weather-api take-home.
Every prompt given to the AI assistant (Claude Code) is appended here verbatim, in order.

================================================================================
Prompt 1 — 2026-12-29
================================================================================
Let's start building.

Requirements:
1. API supposed to be implemented on Go programming language.
2. Every Prompt required to be saved in docs/prompts.txt.
3. CLAUDE.md suppose to have those rules.
4. Use skills for go coding standards.
5. Every step shall be commited to Git repo.
6. I'm choosing to implement weather API.
7. Code supposed to be 100% covered with unit tests and follow SOLID principles
8. Extra features like throttling requests is not supposed to be in an initial implementation
9. At each phase code supposed to be working
10. Add GitHub actions to run auto tests at CI/CD
11. Ensure e2e testing is also implemented and can be run as a script locally and if possible shall be implemented for GitHub actions

Steps I see so far required to be done:

1. Create CLAUDE.md rules
2. Install and use locally skills for documentation writing and for Go best practices
3. Update README.md file to reflecting the actual state of the solution
4. Create basic Go API web application
5. Ensure this machine is using the latest Go installed
6. Find from which API can we fetch weather
7. Implement first basic version of application which is able to fetch the weather from free API
8. Search what is the current modern best way in Go to instrument the API calls and have health/metrics endpoints, and add it
9. Add solution for logging
10. Implement DOCKER file from where it's possible to run
11. Add GitHub actions with automated tests

--- Clarifications answered during planning ---
Q: Which free weather API should the service call?
A: Open-Meteo (Recommended)
Q: How should the project 'install skills locally'?
A: Local-only enable (Recommended) — enable the tm plugin in .claude/settings.local.json (gitignored).

================================================================================
Prompt 2 — 2026-12-29
================================================================================
At which phase have you stopped when connectivity lost?

Review comments so far:

1. In 0002-instrumentation.md
> Liveness (`/health`) checks nothing external.
That's not correct - health endpoint supposed to check the connectivity with external API, if external API is unhealthy our service will be unhealthy as well

2. api.md - that would be better to use some solution (I forgot how it called, but when you are exposing some HTML with API description - I don't know what is used in Go but in C# it was Swagger which is allowing not just document API for people who is implementing it but also document API for end users and it's based on the code which is reducing the possibility to have obsolete documentation)

3. In the implementation it's better to add retry logic for use cases when external API is temporarily unavailable

--- Clarifications answered ---
Q: How should /health include Open-Meteo?
A: Split: /health deep, /livez shallow (Recommended) — /health checks Open-Meteo via a cached background probe and returns 503 when it is down; /ready follows /health; /livez stays process-only for Docker/Kubernetes liveness.
Q: Which OpenAPI (Swagger) approach for generated, browsable API docs?
A: oapi-codegen, spec-first (Recommended) — openapi.yaml is the source of truth, a strict net/http server interface is generated, Swagger UI served at /docs; generated code excluded from the coverage gate.
