# Switchyard developer commands: run the four services together, and check
# and test the stack. Each service builds and tests itself in its own repo.
# `make help` lists the targets. Needs a POSIX shell: on Windows, Git Bash
# or WSL.

SHELL := sh

# ---- Settings: override on the command line ---------------------------------

# The GitHub organisation the service repos live in, cloned by make repos.
ORG ?= switchyard-hq
# The service repos, cloned beside this one (deploy/compose.yaml builds them).
SERVICE_REPOS = llm-gateway team-manager usage-ledger admin-console
OLLAMA_MODEL ?= gemma3:270m
# The edge image's name, and the most it may weigh, in MB.
IMAGE        ?= switchyard-edge
IMAGE_MAX_MB ?= 30
# promtool comes in the Prometheus image; keep in step with deploy/compose.yaml.
PROMETHEUS_IMAGE ?= prom/prometheus:v3.17.0
# Where the acceptance tests point: tests/acceptance/config/configuration-$(ENV).yaml.
ENV            ?= local
TAVERN_VERSION ?= 4.0.2

COMPOSE = docker compose -f deploy/compose.yaml
OVERRIDES = compose.local-llm.yaml compose.mock-llm.yaml compose.tls.yaml

.PHONY: help all repos check-deploy check-observability docker \
	up up-mock-llm up-local-llm up-tls certs down secrets test-acceptance

# ---- Everyday ---------------------------------------------------------------

help: ## List the targets.
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/'

all: check-deploy check-observability ## Every check a PR needs that runs without a stack.

repos: ## Clone the service repos beside this one, where the stack builds them from; pull those already there.
	@for repo in $(SERVICE_REPOS); do \
		if [ -d "../$$repo/.git" ]; then git -C "../$$repo" pull --ff-only --quiet && echo "pulled ../$$repo"; \
		else git clone --quiet "https://github.com/$(ORG)/$$repo.git" "../$$repo" && echo "cloned ../$$repo"; fi; \
	done

# ---- Checks -----------------------------------------------------------------

check-deploy: secrets ## Check the Compose file with every override.
	$(COMPOSE) config --quiet
	@for override in $(OVERRIDES); do \
		$(COMPOSE) -f "deploy/$$override" config --quiet && echo "deploy/$$override: ok" || exit 1; \
	done

check-observability: ## Check the Prometheus config and recording rules, and unit-test the SLO rules (promtool, in Docker).
	MSYS_NO_PATHCONV=1 docker run --rm --entrypoint promtool -v "$(CURDIR)/deploy/prometheus:/etc/prometheus:ro" \
		$(PROMETHEUS_IMAGE) check config /etc/prometheus/prometheus.yml
	MSYS_NO_PATHCONV=1 docker run --rm --entrypoint promtool -v "$(CURDIR)/deploy/prometheus:/etc/prometheus:ro" \
		-w /etc/prometheus/tests $(PROMETHEUS_IMAGE) test rules slo_test.yml

docker: ## Build the edge image; fail if it is over IMAGE_MAX_MB.
	docker build -t $(IMAGE) -f deploy/docker/edge.Dockerfile .
	@size=$$(docker image inspect $(IMAGE) --format '{{.Size}}'); \
	echo "image $(IMAGE): $$((size / 1000000)) MB (budget $(IMAGE_MAX_MB) MB)"; \
	test $$size -le $$(($(IMAGE_MAX_MB) * 1000000))

# ---- Run the stack ----------------------------------------------------------

up: secrets ## Start the local stack on :8080 and Grafana on :3000; the Gemini key comes from .env.
	$(COMPOSE) up -d --build --wait

up-mock-llm: secrets ## The local stack with the mock provider in place of Gemini: no API key needed.
	$(COMPOSE) -f deploy/compose.mock-llm.yaml up -d --build --wait

up-local-llm: secrets ## The local stack with Ollama first in the chain and Gemini behind it; pulls the model once.
	$(COMPOSE) -f deploy/compose.local-llm.yaml up -d --build --wait
	$(COMPOSE) -f deploy/compose.local-llm.yaml exec ollama ollama pull $(OLLAMA_MODEL)

up-tls: secrets certs ## The local stack with TLS at the edge on https://localhost:8443.
	$(COMPOSE) -f deploy/compose.tls.yaml up -d --build --wait

certs: ## Write a local TLS certificate for the edge to deploy/certs/ (git-ignored): mkcert if installed, else self-signed.
	@mkdir -p deploy/certs
	@test -s deploy/certs/edge.pem || \
		if command -v mkcert >/dev/null; then \
			mkcert -cert-file deploy/certs/edge.pem -key-file deploy/certs/edge-key.pem localhost 127.0.0.1; \
		else \
			MSYS_NO_PATHCONV=1 openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 365 \
				-subj /CN=localhost -addext subjectAltName=DNS:localhost,IP:127.0.0.1 \
				-keyout deploy/certs/edge-key.pem -out deploy/certs/edge.pem 2>/dev/null && \
			echo "self-signed: curl --cacert deploy/certs/edge.pem (mkcert makes one your browser trusts)"; \
		fi
	@chmod 644 deploy/certs/edge-key.pem

down: ## Stop the local stack, with any override's services (data volumes are kept; add -v to docker compose to drop them).
	$(COMPOSE) down --remove-orphans

secrets: ## Create the local stack's secrets in deploy/secrets/ (git-ignored) if they are missing.
	@mkdir -p deploy/secrets
	@test -s deploy/secrets/postgres_password || \
		(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/postgres_password)
	@# Each service's own database role (postgres/create-service-databases.sh) and its URL.
	@for service in team_manager usage_ledger; do \
		test -s deploy/secrets/$${service}_db_password || \
			(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/$${service}_db_password); \
		test -s deploy/secrets/$${service}_database_url || \
			printf 'postgres://%s:%s@postgres:5432/%s?sslmode=disable' "$$service" \
			"$$(cat deploy/secrets/$${service}_db_password)" "$$service" > deploy/secrets/$${service}_database_url; \
	done
	@test -s deploy/secrets/admin_token || \
		(head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/admin_token)
	@# What the gateways send the internal APIs of team-manager and usage-ledger.
	@test -s deploy/secrets/service_token || \
		(head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' > deploy/secrets/service_token)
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

# ---- Tests against the running stack ----------------------------------------

test-acceptance: ## YAML acceptance tests (pytest + Tavern, in Docker) against the running stack: ENV=local (the token comes from deploy/secrets).
	MSYS_NO_PATHCONV=1 docker run --rm --add-host=host.docker.internal:host-gateway \
		-e SWITCHYARD_ADMIN_TOKEN="$${SWITCHYARD_ADMIN_TOKEN:-$$(cat deploy/secrets/admin_token 2>/dev/null)}" \
		-e ACCEPTANCE_RUN_ID=$$(date +%s) \
		-v "$(CURDIR)/tests/acceptance:/acceptance:ro" -w /acceptance python:3.13-slim sh -c \
		'pip install -q --root-user-action=ignore tavern==$(TAVERN_VERSION) && \
		pytest -p no:cacheprovider -v --tavern-global-cfg config/configuration-$(ENV).yaml'
