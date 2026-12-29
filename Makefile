BINARY := bin/weather-api

.PHONY: build run fmt fmt-check vet lint test cover e2e e2e-live check clean

build: ## Build the service binary into bin/
	go build -trimpath -o $(BINARY) ./cmd/weather-api

run: ## Run the service locally on :8080
	go run ./cmd/weather-api

fmt: ## Format all Go code
	gofmt -w .

fmt-check: ## Fail if any Go file is not gofmt-formatted
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then echo "not gofmt-formatted:"; echo "$$unformatted"; exit 1; fi

vet: ## Run go vet, including the e2e-tagged files
	go vet -tags e2e ./...

lint: ## Run golangci-lint
	golangci-lint run ./...

test: ## Run unit tests with the race detector
	go test -race ./...

cover: ## Run unit tests and enforce 100% coverage
	./scripts/coverage.sh

e2e: ## Run the end-to-end suite against the stub upstream
	./scripts/e2e.sh

e2e-live: ## Run the end-to-end suite against the real Open-Meteo
	E2E_LIVE=1 ./scripts/e2e.sh

check: fmt-check vet lint cover build ## Everything CI runs before e2e

clean: ## Remove build and coverage output
	rm -rf bin coverage.out
