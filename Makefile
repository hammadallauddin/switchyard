# Switchyard developer commands. `make help` lists them.
# Needs a POSIX shell: on Windows, Git Bash or WSL.

SHELL := sh
GO    ?= go
COMMA := ,

# ---- Settings: override on the command line, e.g. make test RACE=-race ------

# Lowest total test coverage allowed, in percent.
COVER_MIN ?= 80
# Set to -race to run tests with the race detector (needs cgo and a C compiler).
RACE ?=
# The image's name, and the most it may weigh, in MB.
IMAGE        ?= switchyard
IMAGE_MAX_MB ?= 30
# sqlc, run in Docker so nobody needs it installed.
SQLC_IMAGE ?= sqlc/sqlc:1.30.0
# promtool comes in the Prometheus image; keep in step with deploy/compose.yaml.
PROMETHEUS_IMAGE ?= prom/prometheus:v3.17.0
# Packages with integration tests (//go:build integration).
INTEGRATION_PKGS = $(sort $(dir $(shell grep -rl --include='*_test.go' '^//go:build integration' internal)))
# Where the acceptance tests point: tests/acceptance/config/configuration-$(ENV).yaml.
ENV            ?= local
TAVERN_VERSION ?= 4.0.2

.PHONY: help all fmt tidy docs generate lint build docker up down secrets check-observability \
	test test-integration test-e2e test-acceptance acceptance-coverage cover clean \
	console-check console-test console-e2e

# ---- Everyday ---------------------------------------------------------------

help: ## List the targets.
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/'

all: clean tidy docs lint test acceptance-coverage cover build ## Everything a PR needs, no Docker.

# ---- Code -------------------------------------------------------------------

fmt: ## Format the code.
	golangci-lint fmt

tidy: ## Tidy go.mod and go.sum.
	$(GO) mod tidy

docs: ## Generate api/openapi/switchyard.{yaml,json} from the swag comments in internal/infra/rest.
	$(GO) tool swag fmt -d internal/infra/rest
	$(GO) tool swag init --quiet -d internal/infra/rest -g rest.go -o api/openapi --outputTypes json,yaml
	mv api/openapi/swagger.json api/openapi/switchyard.json
	mv api/openapi/swagger.yaml api/openapi/switchyard.yaml

generate: ## Generate internal/infra/postgres/queries from resources/database (sqlc, in Docker).
	MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR):/src" -w /src $(SQLC_IMAGE) generate

lint: ## Run every linter, test files included.
	golangci-lint run --build-tags=e2e,integration

# ---- Build and run ----------------------------------------------------------

build: ## Build bin/service.
	$(GO) build -trimpath -o bin/service ./cmd/service

docker: ## Build the image; fail if it is over IMAGE_MAX_MB.
	docker build -t $(IMAGE) .
	@size=$$(docker image inspect $(IMAGE) --format '{{.Size}}'); \
	echo "image $(IMAGE): $$((size / 1000000)) MB (budget $(IMAGE_MAX_MB) MB)"; \
	test $$size -le $$(($(IMAGE_MAX_MB) * 1000000))

up: secrets ## Start the local stack on :8080 and Grafana on :3000; the Gemini key comes from .env.
	docker compose -f deploy/compose.yaml up -d --build --wait

down: ## Stop the local stack (data volumes are kept; add -v to docker compose to drop them).
	docker compose -f deploy/compose.yaml down

secrets: ## Create the local stack's secrets in deploy/secrets/ (git-ignored) if they are missing.
	@mkdir -p deploy/secrets
	@test -s deploy/secrets/postgres_password || \
		(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/postgres_password)
	@test -s deploy/secrets/database_url || \
		printf 'postgres://switchyard:%s@postgres:5432/switchyard?sslmode=disable' \
		"$$(cat deploy/secrets/postgres_password)" > deploy/secrets/database_url
	@test -s deploy/secrets/admin_token || \
		(head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/admin_token)
	@test -s deploy/secrets/valkey_password || \
		(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/valkey_password)
	@test -s deploy/secrets/valkey_exporter_password || \
		(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/valkey_exporter_password)
	@printf '{"redis://exporter@valkey:6379":"%s"}' "$$(cat deploy/secrets/valkey_exporter_password)" \
		> deploy/secrets/valkey_exporter.json
	@# The ACL holds password hashes only; it is rebuilt each time from the password files.
	@printf 'user default off\nuser switchyard on #%s ~ratelimit:* ~spend:* -@all +@read +@write +@scripting +@connection\nuser exporter on #%s -@all +hello +auth +ping +client|setname +info +slowlog|get +slowlog|len +latency|latest +latency|histogram +dbsize +select\n' \
		"$$(tr -d '\n' < deploy/secrets/valkey_password | sha256sum | cut -d' ' -f1)" \
		"$$(tr -d '\n' < deploy/secrets/valkey_exporter_password | sha256sum | cut -d' ' -f1)" \
		> deploy/secrets/valkey_users.acl
	@test -s deploy/secrets/grafana_admin_password || \
		(head -c 24 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/grafana_admin_password)

check-observability: ## Check the Prometheus config and recording rules, and unit-test the SLO rules (promtool, in Docker).
	MSYS_NO_PATHCONV=1 docker run --rm --entrypoint promtool -v "$(CURDIR)/deploy/prometheus:/etc/prometheus:ro" \
		$(PROMETHEUS_IMAGE) check config /etc/prometheus/prometheus.yml
	MSYS_NO_PATHCONV=1 docker run --rm --entrypoint promtool -v "$(CURDIR)/deploy/prometheus:/etc/prometheus:ro" \
		-w /etc/prometheus/tests $(PROMETHEUS_IMAGE) test rules slo_test.yml

# ---- Tests ------------------------------------------------------------------

test: ## Unit tests (not acceptance-coverage, its own step); coverage data in coverage/unit.
	@rm -rf coverage/unit && mkdir -p coverage/unit
	$(GO) test $(RACE) -skip '^TestAcceptance_' -cover -coverpkg=./internal/... ./... -args -test.gocoverdir="$(CURDIR)/coverage/unit"

test-integration: ## Integration tests (needs Docker); coverage data in coverage/integration.
	@rm -rf coverage/integration && mkdir -p coverage/integration
	$(GO) test $(RACE) -tags=integration -cover -coverpkg=./internal/... $(addprefix ./,$(INTEGRATION_PKGS)) -args -test.gocoverdir="$(CURDIR)/coverage/integration"

test-e2e: ## End-to-end spec: the real service against the mock provider.
	$(GO) test -tags=e2e -count=1 ./cmd/service/

test-acceptance: ## YAML acceptance tests (pytest + Tavern, in Docker) against a running service: ENV=local (the token comes from deploy/secrets).
	MSYS_NO_PATHCONV=1 docker run --rm --add-host=host.docker.internal:host-gateway \
		-e SWITCHYARD_ADMIN_TOKEN="$${SWITCHYARD_ADMIN_TOKEN:-$$(cat deploy/secrets/admin_token 2>/dev/null)}" \
		-e ACCEPTANCE_RUN_ID=$$(date +%s) \
		-v "$(CURDIR)/tests/acceptance:/acceptance:ro" -w /acceptance python:3.13-slim sh -c \
		'pip install -q --root-user-action=ignore tavern==$(TAVERN_VERSION) && \
		pytest -p no:cacheprovider -v --tavern-global-cfg config/configuration-$(ENV).yaml'

acceptance-coverage: ## Check, without running them, that the acceptance tests expect every documented response.
	$(GO) test -count=1 -run TestAcceptance_CoversEveryDocumentedResponse -v ./internal/infra/rest/

cover: ## Merge the coverage data; fail under COVER_MIN percent.
	$(GO) tool covdata textfmt -o coverage/coverage.out \
		-i=coverage/unit$(if $(wildcard coverage/integration/*),$(COMMA)coverage/integration)
	@$(GO) tool cover -func=coverage/coverage.out | tail -n 1 | awk -v min=$(COVER_MIN) \
		'{ total = $$NF + 0; print "coverage " total "% (minimum " min "%)"; exit total < min }'

# ---- Admin console (web/console; needs Node 24) ------------------------------

CONSOLE := cd web/console &&

console-check: ## Console: install, lint, Prettier, typecheck, and check src/api/schema.d.ts matches the API docs.
	$(CONSOLE) npm ci --ignore-scripts --no-audit --no-fund
	$(CONSOLE) npm run lint
	$(CONSOLE) npm run format:check
	$(CONSOLE) npm run typecheck
	$(CONSOLE) npm run gen:api
	git diff --exit-code -- web/console/src/api/schema.d.ts

console-test: ## Console unit tests with coverage (fails under 80%); lcov in web/console/coverage.
	$(CONSOLE) npm run test:coverage

console-e2e: ## Console browser tests (Playwright) on the production build; CONSOLE_URL=... ADMIN_TOKEN=... for a stack.
	$(CONSOLE) npx playwright install chromium $(PLAYWRIGHT_DEPS)
	$(CONSOLE) npm run e2e

clean: ## Remove build and coverage output.
	rm -rf bin coverage
