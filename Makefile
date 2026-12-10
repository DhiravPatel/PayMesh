# PayMesh developer tasks. `make help` lists targets.
# Requires: Go (version in go.mod), Node.js >= 20.19 for `web`, Docker for `docker`/`compose-up`.

SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

GO        ?= go
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT    ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
DATE      ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
BUILD_TAGS ?=
LDFLAGS   := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)
BIN_DIR   := bin
IMAGE     ?= ghcr.io/paymesh/paymesh
FUZZTIME  ?= 30s
GOLANGCI_LINT ?= golangci-lint
COMPOSE_DIR := deploy/compose
WEB_APPS  := dashboard checkout

.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*##/ {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

## ---------------------------------------------------------------- build

.PHONY: build
build: ## Build bin/paymesh (embeds web/*/dist if built with `make web`)
	@for app in $(WEB_APPS); do mkdir -p web/$$app/dist && touch web/$$app/dist/.gitkeep; done
	CGO_ENABLED=0 $(GO) build -trimpath -tags '$(BUILD_TAGS)' -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/paymesh ./cmd/paymesh

.PHONY: build-enterprise
build-enterprise: ## Build with the Enterprise edition (ee/, separate licence)
	$(MAKE) build BUILD_TAGS=enterprise

.PHONY: web
web: ## Build web/dashboard and web/checkout (npm ci && npm run build)
	@for app in $(WEB_APPS); do \
	  if [ -f web/$$app/package.json ]; then \
	    echo "==> web/$$app"; \
	    (cd web/$$app && npm ci --no-audit --no-fund && npm run build); \
	  else echo "==> web/$$app: no package.json, skipped"; fi; \
	  mkdir -p web/$$app/dist && touch web/$$app/dist/.gitkeep; \
	done

## ---------------------------------------------------------------- test

.PHONY: test
test: ## Unit tests with the race detector (integration tests skip without PAYMESH_TEST_DATABASE_URL)
	$(GO) test -race -count=1 ./...

.PHONY: test-integration
test-integration: ## Integration tests: make test-integration PAYMESH_TEST_DATABASE_URL=postgres://...
	@if [ -z "$${PAYMESH_TEST_DATABASE_URL:-}" ]; then \
	  echo "PAYMESH_TEST_DATABASE_URL is required (admin DSN, e.g. postgres://postgres:postgres@localhost:5432/paymesh_test?sslmode=disable)"; \
	  exit 2; fi
	PAYMESH_TEST_DATABASE_URL="$(PAYMESH_TEST_DATABASE_URL)" PAYMESH_TEST_TENANT_GUARD="$${PAYMESH_TEST_TENANT_GUARD:-1}" \
	  $(GO) test -race -count=1 -p 1 -timeout 30m ./...

.PHONY: test-chaos
test-chaos: ## Chaos/operations tests (TST-OPS): real binary, kill -9, DB cut, upgrade, backup. PAYMESH_TEST_FULL=1 for the long run
	@if [ -z "$${PAYMESH_TEST_DATABASE_URL:-}" ]; then \
	  echo "PAYMESH_TEST_DATABASE_URL is required (admin DSN of a superuser, e.g. postgres://postgres@localhost:5432/paymesh_test)"; \
	  exit 2; fi
	PAYMESH_TEST_DATABASE_URL="$(PAYMESH_TEST_DATABASE_URL)" $(GO) test -count=1 -timeout 60m -v ./test/chaos/

.PHONY: test-oracle
test-oracle: ## Appendix A failover oracle (TST-RTE-008)
	$(GO) test ./internal/failover/ -run TestAppendixAOracle -v

.PHONY: traceability
traceability: ## Test-plan traceability matrix (spec test IDs → labelled tests) into dist/evidence, without running tests
	$(GO) run ./tools/evidence -out dist/evidence

.PHONY: evidence
evidence: ## Release evidence bundle (17 §17.2) into dist/evidence; needs PAYMESH_TEST_DATABASE_URL. EXTERNAL=dir adds pentest/load/backup/release inputs
	$(GO) run ./tools/evidence -out dist/evidence -run all -strict $(if $(EXTERNAL),-external $(EXTERNAL),)

.PHONY: fuzz
fuzz: ## Run every Go fuzz target for FUZZTIME each (default 30s)
	@targets=0; \
	for f in $$(grep -rl 'func Fuzz' --include='*_test.go' . | grep -v -E '^\./(sdks|web)/|/node_modules/' | sort); do \
	  pkg="./$$(dirname "$${f#./}")"; \
	  for t in $$(grep -oE '^func (Fuzz[A-Za-z0-9_]+)\(' "$$f" | sed -E 's/^func (Fuzz[A-Za-z0-9_]+)\(/\1/'); do \
	    echo "==> $$pkg $$t ($(FUZZTIME))"; \
	    $(GO) test "$$pkg" -run '^$$' -fuzz "^$$t\$$" -fuzztime $(FUZZTIME); \
	    targets=$$((targets+1)); \
	  done; \
	done; \
	echo "fuzzed $$targets targets"

.PHONY: sdk-test
sdk-test: ## Test the server SDKs (node, python, go, java with a JDK; php when composer is installed)
	@if [ -f sdks/node/package.json ]; then echo "==> sdks/node"; (cd sdks/node && npm ci --no-audit --no-fund && npm run typecheck && npm test); fi
	@if [ -f sdks/python/pyproject.toml ]; then echo "==> sdks/python"; \
	  (cd sdks/python && python3 -m venv .venv && .venv/bin/pip install -q -e ".[dev]" && .venv/bin/python -m pytest -q); fi
	@if [ -f sdks/go/go.mod ]; then echo "==> sdks/go"; (cd sdks/go && $(GO) test -race -count=1 ./...); fi
	@if [ -f sdks/php/composer.json ] && command -v composer >/dev/null; then echo "==> sdks/php"; \
	  (cd sdks/php && composer install -q --no-interaction && vendor/bin/phpunit); else echo "==> sdks/php: composer not found, skipped"; fi
	@if [ -f sdks/java/pom.xml ] && command -v mvn >/dev/null; then echo "==> sdks/java"; \
	  (cd sdks/java && mvn -B -q -ntp verify); \
	elif [ -f sdks/java/pom.xml ] && command -v javac >/dev/null; then echo "==> sdks/java (without Maven)"; sh scripts/test-java-sdk.sh; \
	else echo "==> sdks/java: no JDK, skipped"; fi

## ---------------------------------------------------------------- quality

.PHONY: lint
lint: ## golangci-lint (config: .golangci.yml, includes depguard module boundaries) and go vet
	$(GO) vet ./...
	$(GOLANGCI_LINT) run ./...

.PHONY: vuln
vuln: ## govulncheck
	$(GO) run golang.org/x/vuln/cmd/govulncheck@latest ./...

.PHONY: openapi-check
openapi-check: ## Validate api/openapi.yaml and event schemas (needs: pip install openapi-spec-validator check-jsonschema)
	openapi-spec-validator api/openapi.yaml
	check-jsonschema --check-metaschema api/events/*/*.json

.PHONY: helm-lint
helm-lint: ## helm lint + template with the CI values
	helm lint deploy/helm/paymesh -f deploy/helm/paymesh/ci/test-values.yaml --strict
	helm template paymesh deploy/helm/paymesh -f deploy/helm/paymesh/ci/test-values.yaml > /dev/null

## ---------------------------------------------------------------- containers

.PHONY: docker
docker: ## Build the container image $(IMAGE):$(VERSION)
	docker build -f deploy/docker/Dockerfile -t $(IMAGE):$(VERSION) \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) \
	  --build-arg BUILD_TAGS='$(BUILD_TAGS)' .

.PHONY: compose-up
compose-up: ## Start the Docker Compose stack (creates .env with a random pepper and secrets/master.key if missing)
	@cd $(COMPOSE_DIR); \
	if [ ! -f .env ]; then \
	  pepper="$$(openssl rand -base64 32)"; \
	  owner_pw="$$(openssl rand -hex 24)"; app_pw="$$(openssl rand -hex 24)"; \
	  (umask 077; sed -e "s|^PAYMESH_SECRET_PEPPER=.*|PAYMESH_SECRET_PEPPER=$$pepper|" \
	      -e "s|^POSTGRES_PASSWORD=.*|POSTGRES_PASSWORD=$$owner_pw|" \
	      -e "s|^POSTGRES_APP_PASSWORD=.*|POSTGRES_APP_PASSWORD=$$app_pw|" .env.example > .env); \
	  chmod 0600 .env; \
	  echo "created $(COMPOSE_DIR)/.env with a random PAYMESH_SECRET_PEPPER and database passwords (back it up)"; \
	fi; \
	if [ ! -f secrets/master.key ]; then \
	  mkdir -p secrets; \
	  (umask 077; openssl rand -out secrets/master.key 32); \
	  chmod 0400 secrets/master.key; \
	  if [ "$$(uname -s)" = "Linux" ]; then \
	    echo "chown 65532:65532 secrets/master.key (container user; may prompt for sudo)"; \
	    if [ "$$(id -u)" = "0" ]; then chown 65532:65532 secrets/master.key; else sudo chown 65532:65532 secrets/master.key; fi; \
	  fi; \
	  echo "created $(COMPOSE_DIR)/secrets/master.key (back it up separately from the database)"; \
	fi; \
	docker compose up -d; \
	echo; echo "Next: docker compose -f $(COMPOSE_DIR)/docker-compose.yml exec paymesh paymesh init --tenant-name \"Demo Store\" --admin-email admin@example.com"

.PHONY: compose-down
compose-down: ## Stop the Docker Compose stack (keeps volumes)
	cd $(COMPOSE_DIR) && docker compose down

## ---------------------------------------------------------------- housekeeping

.PHONY: clean
clean: ## Remove build outputs (bin/, dist/, built web assets; keeps dist/.gitkeep)
	rm -rf $(BIN_DIR) dist coverage.out
	@for app in $(WEB_APPS); do \
	  if [ -d web/$$app/dist ]; then find web/$$app/dist -mindepth 1 ! -name .gitkeep -exec rm -rf {} +; fi; \
	done
	$(GO) clean -testcache
