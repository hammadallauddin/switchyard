# Switchyard developer commands (POSIX shell; on Windows use Git Bash or WSL).

SHELL := sh

GO          ?= go
COVER_MIN   ?= 80.0

# -race needs cgo and a C compiler (CI has both; Windows usually doesn't).
CGO_ENABLED_VALUE := $(shell $(GO) env CGO_ENABLED)
C_COMPILER := $(firstword $(shell $(GO) env CC))
HAVE_C_COMPILER := $(shell command -v $(C_COMPILER) >/dev/null 2>&1 && echo yes)
ifeq ($(CGO_ENABLED_VALUE)$(HAVE_C_COMPILER),1yes)
RACE_FLAG := -race
else
RACE_FLAG :=
endif

.PHONY: all help fmt tidy lint test test-integration test-e2e test-acceptance cover build clean

all: clean tidy lint test cover build ## Everything a PR needs locally (no Docker), in order.

help: ## List the targets.
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/'

fmt: ## Format all Go code (gci import order + gofumpt).
	golangci-lint fmt

tidy: ## Tidy go.mod and go.sum.
	$(GO) mod tidy

lint: ## golangci-lint: all linters (go vet included) and the formatting check, test tags included.
	golangci-lint run --build-tags=e2e,integration

define race_note
	@if [ -z "$(RACE_FLAG)" ]; then echo "warning: no C compiler or cgo disabled, running tests without -race (CI runs with -race)"; fi
endef

test: ## Unit tests with coverage data in coverage/unit.
	$(race_note)
	@rm -rf coverage/unit && mkdir -p coverage/unit
	$(GO) test $(RACE_FLAG) -cover -coverpkg=./internal/... ./... -args -test.gocoverdir="$(CURDIR)/coverage/unit"

test-integration: ## Testcontainers tests (needs Docker) with coverage data in coverage/integration.
	$(race_note)
	@rm -rf coverage/integration && mkdir -p coverage/integration
	$(GO) test $(RACE_FLAG) -tags=integration -cover -coverpkg=./internal/... ./... -args -test.gocoverdir="$(CURDIR)/coverage/integration"

# E2E tests (e2e tag): cmd/<service>/main_test.go and tests/e2e.
E2E_TEST_PATTERN := ^Test(E2E|Scenario)_

test-e2e: ## Service e2e (cmd/*/main_test.go) and system scenarios (tests/e2e); needs Docker.
	@pkgs="$$(grep -rl --include='*_test.go' '^//go:build e2e' cmd tests 2>/dev/null | xargs -r -n1 dirname | sort -u | sed 's|^|./|')"; \
	if [ -z "$$pkgs" ]; then echo "test-e2e: no e2e tests yet, skipping"; \
	else $(GO) test -tags=e2e -count=1 -run '$(E2E_TEST_PATTERN)' $$pkgs; fi

# Acceptance tests: pytest + Tavern, YAML only (tests/acceptance/test_*.tavern.yaml),
# run in a Python container so nothing is installed locally. ENV picks
# tests/acceptance/config/configuration-$(ENV).yaml.
ENV            ?= local
PYTHON_IMAGE   ?= python:3.13-slim
TAVERN_VERSION ?= 4.0.2

test-acceptance: ## Black-box tests against a running Switchyard: ENV=local (Docker) or ENV=staging (Render).
	MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR)/tests/acceptance:/acceptance:ro" -w /acceptance \
		--add-host=host.docker.internal:host-gateway $(PYTHON_IMAGE) sh -c \
		'pip install --quiet --disable-pip-version-check --root-user-action=ignore "tavern==$(TAVERN_VERSION)" && \
		pytest -p no:cacheprovider -v --tavern-global-cfg config/configuration-$(ENV).yaml'

cover: ## Merge unit and integration coverage; fail under COVER_MIN percent.
	@mkdir -p coverage/unit coverage/integration
	@dirs="coverage/unit"; \
	if [ -n "$$(ls -A coverage/integration)" ]; then dirs="$$dirs,coverage/integration"; fi; \
	$(GO) tool covdata textfmt -i="$$dirs" -o coverage/coverage.out
	@$(GO) tool cover -func=coverage/coverage.out | tee coverage/summary.txt | tail -n 1
	@total="$$(tail -n 1 coverage/summary.txt | awk '{print $$NF}' | tr -d '%')"; \
	if awk -v t="$$total" -v m="$(COVER_MIN)" 'BEGIN { exit !(t + 0 < m + 0) }'; then \
		echo "coverage $$total% is below $(COVER_MIN)%"; exit 1; \
	fi; \
	echo "coverage $$total% (minimum $(COVER_MIN)%)"

build: ## Build every cmd/* binary into bin/.
	@found=0; for d in cmd/*/; do \
		[ -d "$$d" ] || continue; found=1; \
		name="$$(basename "$$d")"; echo "build $$name"; mkdir -p bin; \
		$(GO) build -trimpath -o "bin/$$name" "./$$d" || exit 1; \
	done; \
	if [ "$$found" -eq 0 ]; then echo "build: no commands in cmd/ yet"; fi

clean: ## Remove build and coverage output.
	rm -rf bin coverage
