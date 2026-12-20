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

.PHONY: all help fmt tidy vet lint test test-integration test-e2e cover build clean

all: clean tidy vet lint test build ## Everything a PR needs locally, in order.

help: ## List the targets.
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/'

fmt: ## Format all Go code (gci import order + gofumpt).
	golangci-lint fmt

tidy: ## Tidy go.mod and go.sum.
	$(GO) mod tidy

vet: ## go vet.
	$(GO) vet ./...

lint: ## gofmt check, go vet and golangci-lint.
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then echo "gofmt needed on:"; echo "$$unformatted"; exit 1; fi
	$(GO) vet ./...
	golangci-lint run

define race_note
	@if [ -z "$(RACE_FLAG)" ]; then echo "warning: no C compiler or cgo disabled, running tests without -race (CI runs with -race)"; fi
endef

test: ## Unit tests with coverage data in cover/unit.
	$(race_note)
	@rm -rf cover/unit && mkdir -p cover/unit
	$(GO) test $(RACE_FLAG) -cover -coverpkg=./internal/... ./... -args -test.gocoverdir="$(CURDIR)/cover/unit"

test-integration: ## Testcontainers tests (needs Docker) with coverage data in cover/integration.
	$(race_note)
	@rm -rf cover/integration && mkdir -p cover/integration
	$(GO) test $(RACE_FLAG) -tags=integration -cover -coverpkg=./internal/... ./... -args -test.gocoverdir="$(CURDIR)/cover/integration"

# E2E tests (e2e tag): cmd/<service>/main_test.go and tests/e2e.
E2E_TEST_PATTERN := ^Test(E2E|Scenario)_

test-e2e: ## Service e2e (cmd/*/main_test.go) and system scenarios (tests/e2e); needs Docker.
	@pkgs="$$(grep -rl --include='*_test.go' '^//go:build e2e' cmd tests 2>/dev/null | xargs -r -n1 dirname | sort -u | sed 's|^|./|')"; \
	if [ -z "$$pkgs" ]; then echo "test-e2e: no e2e tests yet, skipping"; \
	else $(GO) test -tags=e2e -count=1 -run '$(E2E_TEST_PATTERN)' $$pkgs; fi

cover: ## Merge unit and integration coverage; fail under COVER_MIN percent.
	@mkdir -p cover/unit cover/integration
	@dirs="cover/unit"; \
	if [ -n "$$(ls -A cover/integration)" ]; then dirs="$$dirs,cover/integration"; fi; \
	$(GO) tool covdata textfmt -i="$$dirs" -o coverage.out
	@$(GO) tool cover -func=coverage.out | tee cover/summary.txt | tail -n 1
	@total="$$(tail -n 1 cover/summary.txt | awk '{print $$NF}' | tr -d '%')"; \
	if awk -v t="$$total" -v m="$(COVER_MIN)" 'BEGIN { exit !(t + 0 < m + 0) }'; then \
		echo "coverage $$total% is below $(COVER_MIN)%"; exit 1; \
	fi; \
	echo "coverage $$total% (minimum $(COVER_MIN)%)"

build: ## Build every cmd/* binary into bin/.
	@mkdir -p bin
	@found=0; for d in cmd/*/; do \
		[ -d "$$d" ] || continue; found=1; \
		name="$$(basename "$$d")"; echo "build $$name"; \
		$(GO) build -trimpath -o "bin/$$name" "./$$d" || exit 1; \
	done; \
	if [ "$$found" -eq 0 ]; then echo "build: no commands in cmd/ yet"; fi

clean: ## Remove build and coverage output.
	rm -rf bin cover coverage.out
