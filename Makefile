BINARY := bin/weather-api
IMAGE  := weather-api:local

.PHONY: build run run-mysql mysql-up mysql-down mysql-lookups docker-build docker-run e2e-docker generate generate-check fmt fmt-check vet lint vuln test cover e2e e2e-live check clean

build: ## Build the service binary into bin/
	go build -trimpath -o $(BINARY) ./cmd/weather-api

run: ## Run the service locally on :8080, without the lookup log
	go run ./cmd/weather-api

# The local MySQL from compose.yaml. Its credentials are for local development only. The
# port is passed only to these targets, so the e2e suite keeps its own default and can run
# beside a development database.
MYSQL_PORT ?= 13306
LOCAL_MYSQL_DSN := weather:weather@tcp(127.0.0.1:$(MYSQL_PORT))/weather

run-mysql: mysql-up ## Start the local MySQL, then run the service logging lookups to it
	MYSQL_DSN='$(LOCAL_MYSQL_DSN)' go run ./cmd/weather-api

mysql-up: ## Start the local MySQL on 127.0.0.1:$(MYSQL_PORT) and wait until it is healthy
	MYSQL_PORT=$(MYSQL_PORT) docker compose up --detach --wait mysql

mysql-down: ## Stop the local MySQL and delete its data
	docker compose down --volumes

# MYSQL_PWD keeps the password off the command line, so the client does not warn about it.
mysql-lookups: ## Show the 20 most recent logged lookups
	docker compose exec -e MYSQL_PWD=weather mysql mysql --user=weather --table weather --execute \
		'SELECT requested_at, location_query, status_code, duration_ms FROM weather_lookups ORDER BY id DESC LIMIT 20'

docker-build: ## Build the container image
	docker build -t $(IMAGE) .

# The service writes nothing to disk and needs no Linux capabilities, so the container runs
# with a read-only root filesystem, every capability dropped, and no privilege escalation.
DOCKER_HARDENING := --read-only --cap-drop=ALL --security-opt=no-new-privileges

docker-run: docker-build ## Run the container image on :8080, hardened
	docker run --rm $(DOCKER_HARDENING) -p 8080:8080 $(IMAGE)

generate: ## Regenerate the HTTP server and the SQL queries from their sources
	go generate ./...

GENERATED_DIRECTORIES := internal/httpapi/openapi internal/lookuplog/sqlcdb

# Compares against the working tree, not the last commit, so regenerated but uncommitted
# files pass. When it fails, the files have been regenerated: review and commit them.
generate-check: ## Fail if generated code is out of date with its sources
	@before="$$(mktemp -d)"; \
	for directory in $(GENERATED_DIRECTORIES); do \
		mkdir -p "$$before/$$directory" && cp -R "$$directory/." "$$before/$$directory"; \
	done; \
	go generate ./... || exit 1; \
	stale=""; \
	for directory in $(GENERATED_DIRECTORIES); do \
		diff -rq "$$before/$$directory" "$$directory" >/dev/null || stale="$$stale $$directory"; \
	done; \
	rm -rf "$$before"; \
	if [ -n "$$stale" ]; then \
		echo "regenerated stale code in:$$stale; review and commit it"; exit 1; \
	fi

fmt: ## Format all Go code
	gofmt -w .

fmt-check: ## Fail if any Go file is not gofmt-formatted
	@unformatted="$$(gofmt -l $$(git ls-files '*.go' | grep -v '\.gen\.go$$' | grep -v '/sqlcdb/'))"; \
	if [ -n "$$unformatted" ]; then echo "not gofmt-formatted:"; echo "$$unformatted"; exit 1; fi

vet: ## Run go vet, including the e2e- and integration-tagged files
	go vet -tags e2e,integration ./...

lint: ## Run golangci-lint
	golangci-lint run ./...

vuln: ## Report known vulnerabilities reachable from the code
	go tool govulncheck ./...

test: ## Run unit tests with the race detector
	go test -race ./...

cover: ## Run unit and integration tests (needs Docker) and enforce 100% coverage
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
