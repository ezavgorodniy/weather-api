# syntax=docker/dockerfile:1

# Base images are pinned by digest so a rebuild uses the same bytes; update the tag and digest
# together.

# Build stage: a static binary, so the runtime image needs no libc.
FROM golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src

# Download modules in their own layer so code changes do not invalidate it.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/weather-api ./cmd/weather-api

# Runtime stage: distroless has no shell or package manager, and runs as an unprivileged user.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

COPY --from=build /out/weather-api /weather-api

USER nonroot:nonroot
# 8080 serves the API. 9090 is the conventional choice for ADMIN_HTTP_ADDRESS, used only when
# that variable is set; the HEALTHCHECK follows it.
EXPOSE 8080 9090

# Liveness only: an Open-Meteo outage must not mark the container unhealthy (ADR 0004).
HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
    CMD ["/weather-api", "healthcheck"]

ENTRYPOINT ["/weather-api"]
