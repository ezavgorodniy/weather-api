BINARY := bin/weather-api
IMAGE  := weather-api:local

.PHONY: build run docker-build docker-run e2e-docker generate generate-check fmt fmt-check vet lint vuln test cover e2e e2e-live check clean

build: ## Build the service binary into bin/
	go build -trimpath -o $(BINARY) ./cmd/weather-api

run: ## Run the service locally on :8080
	go run ./cmd/weather-api

docker-build: ## Build the container image
	docker build -t $(IMAGE) .

# The service writes nothing to disk and needs no Linux capabilities, so the container runs
# with a read-only root filesystem, every capability dropped, and no privilege escalation.
DOCKER_HARDENING := --read-only --cap-drop=ALL --security-opt=no-new-privileges

docker-run: docker-build ## Run the container image on :8080, hardened
	docker run --rm $(DOCKER_HARDENING) -p 8080:8080 $(IMAGE)

generate: ## Regenerate the HTTP server from api/openapi.yaml
	go generate ./...

GENERATED := internal/httpapi/openapi/openapi.gen.go

# Compares against the working tree, not the last commit, so a regenerated but uncommitted
# file passes. When it fails, the file has been regenerated: review and commit it.
generate-check: ## Fail if generated code is out of date with the specification
	@before="$$(mktemp)"; cp $(GENERATED) "$$before"; \
	go generate ./... && cmp -s "$$before" $(GENERATED); status=$$?; rm -f "$$before"; \
	if [ $$status -ne 0 ]; then \
		echo "$(GENERATED) was stale and has been regenerated: review and commit it"; exit 1; \
	fi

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
