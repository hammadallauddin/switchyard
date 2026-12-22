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
# Packages with integration tests (//go:build integration).
INTEGRATION_PKGS = $(sort $(dir $(shell grep -rl --include='*_test.go' '^//go:build integration' internal)))
# Where the acceptance tests point: tests/acceptance/config/configuration-$(ENV).yaml.
ENV            ?= local
TAVERN_VERSION ?= 4.0.2

.PHONY: help all fmt tidy docs generate lint build docker run \
	test test-integration test-e2e test-acceptance acceptance-coverage cover clean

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

run: ## Run the image on :8080 with the local profile; keys come from .env.
	docker run --rm --env-file .env -p 8080:8080 $(IMAGE)

# ---- Tests ------------------------------------------------------------------

test: ## Unit tests (not acceptance-coverage, its own step); coverage data in coverage/unit.
	@rm -rf coverage/unit && mkdir -p coverage/unit
	$(GO) test $(RACE) -skip '^TestAcceptance_' -cover -coverpkg=./internal/... ./... -args -test.gocoverdir="$(CURDIR)/coverage/unit"

test-integration: ## Integration tests (needs Docker); coverage data in coverage/integration.
	@rm -rf coverage/integration && mkdir -p coverage/integration
	$(GO) test $(RACE) -tags=integration -cover -coverpkg=./internal/... $(addprefix ./,$(INTEGRATION_PKGS)) -args -test.gocoverdir="$(CURDIR)/coverage/integration"

test-e2e: ## End-to-end spec: the real service against the mock provider.
	$(GO) test -tags=e2e -count=1 ./cmd/service/

test-acceptance: ## YAML acceptance tests (pytest + Tavern, in Docker) against a running service: ENV=local; needs SWITCHYARD_ADMIN_TOKEN.
	MSYS_NO_PATHCONV=1 docker run --rm --add-host=host.docker.internal:host-gateway \
		-e SWITCHYARD_ADMIN_TOKEN -e ACCEPTANCE_RUN_ID=$$(date +%s) \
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

clean: ## Remove build and coverage output.
	rm -rf bin coverage
