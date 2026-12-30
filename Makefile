BINARY := bin/weather-api
IMAGE  := weather-api:local

.PHONY: build run docker-build docker-run e2e-docker generate generate-check fmt fmt-check vet lint vuln test cover e2e e2e-live check clean

build: ## Build the service binary into bin/
	go build -trimpath -o $(BINARY) ./cmd/weather-api

run: ## Run the service locally on :8080
	go run ./cmd/weather-api

docker-build: ## Build the container image
	docker build -t $(IMAGE) .

docker-run: docker-build ## Run the container image on :8080
	docker run --rm -p 8080:8080 $(IMAGE)

generate: ## Regenerate the HTTP server from api/openapi.yaml
	go generate ./...

generate-check: generate ## Fail if generated code is out of date with the specification
	@git diff --exit-code -- internal/httpapi/openapi || \
		(echo "generated code is stale: run 'make generate' and commit the result"; exit 1)

fmt: ## Format all Go code
	gofmt -w .

fmt-check: ## Fail if any Go file is not gofmt-formatted
	@unformatted="$$(gofmt -l $$(git ls-files '*.go' | grep -v '\.gen\.go$$'))"; \
	if [ -n "$$unformatted" ]; then echo "not gofmt-formatted:"; echo "$$unformatted"; exit 1; fi

vet: ## Run go vet, including the e2e-tagged files
	go vet -tags e2e ./...

lint: ## Run golangci-lint
	golangci-lint run ./...

vuln: ## Report known vulnerabilities reachable from the code
	go tool govulncheck ./...

test: ## Run unit tests with the race detector
	go test -race ./...

cover: ## Run unit tests and enforce 100% coverage
	./scripts/coverage.sh

e2e: ## Run the end-to-end suite against the stub upstream
	./scripts/e2e.sh

e2e-live: ## Run the end-to-end suite against the real Open-Meteo
	E2E_LIVE=1 ./scripts/e2e.sh

e2e-docker: docker-build ## Run the end-to-end suite against the container image
	E2E_TARGET=docker E2E_IMAGE=$(IMAGE) ./scripts/e2e.sh

check: generate-check fmt-check vet lint vuln cover build ## Everything CI runs before e2e

clean: ## Remove build and coverage output
	rm -rf bin coverage.out coverage.out.all
