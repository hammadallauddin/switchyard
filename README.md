# Switchyard

**A self-hosted LLM traffic control plane.** Switchyard sits between your applications and LLM providers (Google Gemini first, any other provider by config) and gives every team its own API key, rate limit and monthly budget, fails over between providers and keys without the application noticing, and reports exactly what each team spends.

[![Quality checks](https://github.com/hammadallauddin/switchyard/actions/workflows/quality-checks.yml/badge.svg)](https://github.com/hammadallauddin/switchyard/actions/workflows/quality-checks.yml)
[![Quality Gate](https://sonarcloud.io/api/project_badges/measure?project=hammadallauddin_switchyard&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=hammadallauddin_switchyard)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=hammadallauddin_switchyard&metric=coverage)](https://sonarcloud.io/summary/new_code?id=hammadallauddin_switchyard)
[![Go](https://img.shields.io/github/go-mod/go-version/hammadallauddin/switchyard)](go.mod)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

> **Status:** early development. This README describes only what is merged; sections are added as features land.

**Owner:** [@hammadallauddin](https://github.com/hammadallauddin)

### Scope right now

| Built | Not built yet |
|---|---|
| `internal/platform`: config loading, secrets that never print, structured logging with redaction, health checks, graceful HTTP shutdown | Console |
| Provider layer: a provider-neutral chat model, a provider factory, and Gemini, OpenAI-compatible and Anthropic adapters, each answering whole or streamed | |
| The gateway: OpenAI-compatible `/v1/chat/completions` (whole or streamed) over one model chain, with retries, backoff, fallback and circuit breakers; Swagger docs generated from code | Observability stack, load and chaos tests |
| The control plane: an admin API (`/admin/v1`, bearer token, lockout and audit) for teams, their limits and budgets, and API keys (stored as hashes), in PostgreSQL; domain events relayed to Kafka through an outbox | |
| Gateway policy: team API keys (an in-memory snapshot reloaded on change events), per-team rate limits and monthly budgets shared through Valkey, with a degraded mode when Valkey is down, and a usage event per call on Kafka | |
| The ledger: every usage event read from Kafka into PostgreSQL (once each, by event ID), daily spend totals per team and model, spend reports on the admin API, budgets reseeded from it, raw events kept 90 days | |
| A local Docker Compose stack: two service replicas behind an nginx edge, PostgreSQL, Kafka, Valkey; backup and restore scripts | |
| The service binary (`cmd/service`): one config file per profile, a mock LLM provider with fault injection, e2e and YAML acceptance tests, a 17 MB image | |
| CI: lint, unit and e2e tests, SonarQube quality gate (≥ 80% coverage), image, secret, dependency and code security scans | |

## Why Switchyard

Kestrel Commerce, a mid-sized online retailer, runs three teams on Gemini: **support-assist** (a customer-support copilot), **catalog-search** (query rewriting for product search) and **insights** (nightly review summaries). Every team calls Gemini directly with shared keys, and that causes real problems:

| | Pain point |
|---|---|
| P1 | When a key hits its quota, the support copilot fails in front of customers. |
| P2 | A runaway batch job can spend a month's budget overnight, and nobody notices until the invoice. |
| P3 | One team's traffic spike starves the others on the same key. |
| P4 | Revoking a leaked key means redeploying every service. |
| P5 | Finance can't see what each team spends. |
| P6 | Switching or adding a provider means changing application code. |
| P7 | When a provider is down, every app hangs or errors in its own way. |

Switchyard fixes these in one place, without changing how applications call the API: they keep using any OpenAI-compatible SDK.

## Features

Planned; each feature will be proven by an automated scenario test:

| Feature | Fixes | Scenario |
|---|---|---|
| Automatic failover across keys and providers | P1, P7 | S1 |
| Per-team monthly budgets, enforced before each call | P2 | S2 |
| Per-team rate limits | P3 | S3 |
| Instant key revocation across all gateways | P4 | S4 |
| Clean errors when a stream breaks mid-answer | P7 | S5 |
| Spend reports by team, model and day | P5 | S6 |
| New providers by config (factory pattern) | P6 | S7 |
| Bounded failure when every provider is down | P7 | S8 |

## Tech stack

| Area | Choice |
|---|---|
| Language | Go 1.27, one module |
| HTTP | standard library `net/http` (`ServeMux` method patterns) |
| Logging | `log/slog`, JSON, with secret redaction |
| Config | YAML (`go.yaml.in/yaml/v3`), unknown keys rejected |
| Data | PostgreSQL (pgx, sqlc, goose), Kafka (franz-go; `apache/kafka-native` locally), Valkey (go-redis) |
| Edge | nginx |
| Tests | `testing` + testify; `httptest` fakes for providers; Testcontainers for PostgreSQL, Kafka and Valkey |
| Containers | one multi-stage Dockerfile; distroless, non-root run image |
| Quality | golangci-lint v2 (`default: all`), SonarQube Cloud, Trivy, gitleaks, govulncheck, CodeQL, Dependabot |

## Providers

Applications send one provider-neutral request; an adapter translates it for each provider. Provider instances are built from config by a factory, so adding a provider means registering its type, not changing the code that uses providers.

| Type | Adapter | Notes |
|---|---|---|
| `gemini` | `internal/integrations/gemini` | `generateContent`; thinking tokens are counted as output (Gemini bills them that way); the reasoning level maps to `thinkingLevel` |
| `openai` | `internal/integrations/openaicompat` | Chat Completions; key required; sends `max_completion_tokens` and `reasoning_effort` |
| `openai_compatible` | `internal/integrations/openaicompat` | Any server that speaks the OpenAI API (Ollama, vLLM, LM Studio); base URL required, key optional |
| `anthropic` | `internal/integrations/anthropic` | Messages API, version `2026-10-21`; system messages go to the top-level `system` field; `max_tokens` is always sent (16000 if unset); reasoning maps to `output_config.effort` (`minimal` → `low`); `temperature`/`top_p` are not sent, as that version rejects them |

### Streaming

Every adapter streams. Chunks arrive on a channel; the last one carries the finish reason and token usage. An error before the stream starts is returned directly; a failure during it (dropped connection, error event, or a stream that ends before the answer finishes) arrives as a final chunk with a classified error, so the router can tell a retryable cut from a real refusal. Cancelling the request's context stops the upstream call and closes the channel. The provider timeout bounds only the wait for the answer to start, never a long answer. `internal/infra/sse` reads providers' server-sent events and will write the gateway's.

Every failure is classified as retryable (408, 429, 5xx, timeouts, dropped connections) or not (other 4xx, a cancelled request), and keeps the wait the provider asked for (`Retry-After`, Gemini's `RetryInfo`), so the router can retry, fall back or stop. A prompt Gemini blocks is an answer with `finish_reason: content_filter`, not an error.

### The mock provider

`internal/mock/llm` pretends to be Gemini and an OpenAI-compatible server, so tests run without API keys and cost nothing. It is test infrastructure, not part of the product, and has no binary: tests start it in-process (`httptest.NewServer(llm.NewServer(llm.Config{}).Handler())`). It answers with a fixed reply (streamed word by word when asked), counts tokens as characters ÷ 4, and can be told to fail over HTTP:

```sh
# The next two requests for gemini-3.6-flash get a 429, as if its quota ran out.
POST /_mock/faults   {"match": "gemini-3.6-flash", "status": 429, "times": 2}
# Which models were called, and how often.
GET  /_mock/requests
```

| Fault field | Meaning |
|---|---|
| `match` | model the fault applies to; empty means every model |
| `status` | fail with this 4xx/5xx, in the provider's own error format |
| `times` | how many requests it applies to; `0` means until cleared |
| `delay_ms` | wait this long before answering |
| `cut_after_chunks` | drop the connection after this many streamed chunks |

`DELETE /_mock/faults` clears faults and `DELETE /_mock/requests` resets the counts.

## Getting started

You need Go 1.27, `make` (Windows: `winget install ezwinports.make`, or WSL) and [golangci-lint](https://golangci-lint.run/welcome/install/) v2.

```sh
git clone git@github.com:hammadallauddin/switchyard.git
cd switchyard
make all

# Run the local stack in Docker Compose: two service replicas behind an
# nginx edge on :8080, PostgreSQL, Kafka and Valkey.
# .env (git-ignored) holds GEMINI_API_KEY=<your key>; Gemini's free tier is enough.
# The database and Valkey passwords and the admin token are generated into deploy/secrets/.
make up        # make down stops it
```

Create a team and a key with the admin API, then call the gateway like the OpenAI API (the `model` field is optional and ignored):

```sh
ADMIN="Authorization: Bearer $(cat deploy/secrets/admin_token)"
TEAM=$(curl -s localhost:8080/admin/v1/teams -H "$ADMIN" \
  -d '{"slug":"demo","name":"Demo","rps":5,"burst":10,"budget_micros":5000000}' | sed 's/.*"id":"\([^"]*\)".*/\1/')
KEY=$(curl -s localhost:8080/admin/v1/teams/$TEAM/keys -H "$ADMIN" -d '{"name":"laptop"}' \
  | sed 's/.*"key":"\([^"]*\)".*/\1/')
curl localhost:8080/v1/chat/completions -H "Authorization: Bearer $KEY" \
  -d '{"messages":[{"role":"user","content":"Hello!"}]}'
```

A new key works within about a second, once each replica has reloaded its key snapshot.

### What a call goes through

1. **Key**: the bearer key is hashed and looked up in the replica's in-memory snapshot (401 if unknown, revoked or expired; 503 before the first load).
2. **Rate limit**: the team's token bucket in Valkey, shared by every replica (429 with `Retry-After`). If Valkey is down, calls are let through.
3. **Budget**: the most the call can cost (the costliest chain entry at its output limit) is reserved against the team's month in Valkey (429 `budget_exceeded`). If Valkey is down, each replica may spend its share of what was left (503 `budget_unavailable` when nothing is known).
4. **Route**: the model chain, with retries, fallback and circuit breakers.
5. **Settle**: the reservation becomes the real cost of the entry that answered (a stream when it ends; a broken stream is charged for what was delivered), and a usage event goes to Kafka topic `switchyard.usage.v1` (schema in `resources/schemas/usage-event.v1.json`).
6. **Ledger**: the replicas, as the Kafka consumer group `switchyard-ledger`, store each event in PostgreSQL (a redelivered event, known by its `event_id`, is ignored) and add it to the team's daily totals. If a team's month counter is missing from Valkey, the next call seeds it from the ledger.

Prices are per chain entry in the config (`input_usd_per_1m`, `output_usd_per_1m`; zero for a free tier).

### Spend reports

The admin API reads the ledger (it records a call a moment after it ends):

```sh
curl "localhost:8080/admin/v1/spend/month-to-date?team=$TEAM" -H "$ADMIN"                  # this month, or &month=2026-12
curl "localhost:8080/admin/v1/reports/spend?from=2026-12-01&to=2026-12-31&group_by=model" -H "$ADMIN"  # or team, day
curl localhost:8080/admin/v1/keys/last-used -H "$ADMIN"
```

Raw usage events are kept for `ledger.retention.keep` (90 days) and deleted daily, one replica at a time; the daily totals are kept for good.

### Backup and restore

```sh
scripts/ops/backup.sh                                       # backups/switchyard-<UTC>.dump (pg_dump custom format)
docker compose -f deploy/compose.yaml stop switchyard       # no writes during the restore
scripts/ops/restore.sh backups/switchyard-20261222T141054Z.dump
docker compose -f deploy/compose.yaml start switchyard
```

The restore replaces the database's contents in one transaction. Checked by hand on the local stack (2026-12-22): a team created after the backup was gone after the restore, and the teams, keys and ledger rows in the backup were back.

The API docs are at <http://localhost:8080/docs> (Swagger UI). They are generated from the comments on the handlers: `make docs` writes `api/openapi/switchyard.yaml` and `.json`.

### Configuration

The project has **one config file per profile** in `resources/config/`: `configuration-local.yaml` (a developer machine, running in Docker; the default) and `configuration-test.yaml` (the e2e tests). Each file holds every setting of the service, in blocks such as `server:`, and says at the top which environment it is for. `PROFILE` picks the file; `-config <path>` overrides it. Unknown keys are errors, and the service logs which file it loaded. Files name the env var that holds a secret, never the secret.

The `model:` block is the one chain of provider/model pairs every AI request tries, in order. The local profile uses two free Gemini models with one key.

### Secrets

Secrets (provider API keys, later database passwords) never go in config files, the image or git. A config file names the environment variable that holds each one, and the service reads it at startup into a `platform.Secret`, which prints as `[REDACTED]` in logs. Where the variables come from:

| Where | Source |
|---|---|
| Local (Docker Compose) | `GEMINI_API_KEY` from a git-ignored `.env`; the database URL, admin token and Valkey password (with its ACL file, which holds only a hash) as Compose secrets generated by `make up` in git-ignored `deploy/secrets/`, read through `<NAME>_FILE` (`.env` is also kept out of the image's build context) |
| CI | GitHub Actions secrets |
| deployed environments (later) | the platform's secret store, injected as env vars |

## Testing

| Level | Command | Needs Docker |
|---|---|---|
| Lint | `make lint` | no |
| Unit | `make test` | no |
| Integration | `make test-integration` | yes |
| End to end (the service against the mock provider) | `make test-e2e` | no |
| Acceptance (YAML, pytest + Tavern) against a running service | `make test-acceptance ENV=local` | yes |
| Acceptance coverage: every documented response code has an acceptance test (nothing runs) | `make acceptance-coverage` | no |
| Coverage (fails under 80%) | `make cover` | no |
| Everything a PR needs (all of the above that don't need Docker) | `make all` | no |
| Unit tests with the race detector, in a container | `docker build --target tests .` | yes |

`make test RACE=-race` turns on the race detector, which needs a C compiler; CI always uses it, and the Docker `tests` stage runs it on any machine.

## Project structure

```text
cmd/service/                     the one Switchyard binary (main.go wiring, main_test.go end-to-end spec)
api/openapi/                     the generated API docs (make docs), embedded in the binary
internal/domain/chat/            provider-neutral chat request, response, stream chunk and token usage
internal/domain/policy/          the model chain (route), its prices and rules
internal/domain/budget/          money (micro-dollars), prices, cost and estimates
internal/domain/tenancy/         teams, API keys, limits and their events
internal/domain/usage/           the usage event of one gateway call, and the report vocabulary (periods, groupings)
internal/app/routing/            the router: retries, backoff, fallback, circuit breakers
internal/app/provider/           the Provider port, its error classification and the provider factory
internal/app/access/             the gateway's key snapshot and the syncer that reloads it
internal/app/admin/              the control plane's use cases: teams, limits, budgets, keys
internal/app/completion/         a chat call within the team's budget, settled and recorded
internal/app/spending/           budget reservations, with the degraded mode
internal/app/retention/          deletes the ledger's old raw usage events on a schedule
internal/infra/rest/             the HTTP edge: the route table in rest.go, one controller per area
internal/infra/sse/              server-sent events: reader for provider streams, writer for clients
internal/infra/postgres/         the repository (sqlc), the outbox and its events, the ledger store
internal/infra/outboxrelay/      relays outbox rows to Kafka
internal/infra/changefeed/       turns tenancy events on Kafka into key reloads
internal/infra/valkey/           rate-limit and spend counters (Lua scripts)
internal/infra/usagefeed/        publishes usage events to Kafka, and reads them into the ledger
internal/integrations/anthropic/ Anthropic Messages adapter
internal/integrations/gemini/    Google Gemini adapter
internal/integrations/openaicompat/  OpenAI and OpenAI-compatible adapter
internal/mock/llm/               the stand-in provider: fake APIs, request counts, fault injection (mock servers live under internal/mock/)
internal/platform/               shared plumbing: config, secrets, logging, health, graceful shutdown
resources/config/                one config file per profile: configuration-<profile>.yaml
resources/database/              migrations and sqlc queries
resources/schemas/               JSON Schemas of the Kafka events
deploy/                          Docker Compose, the nginx edge config
scripts/ops/                     database backup and restore
tests/acceptance/                YAML acceptance tests and their per-environment configs
docs/adding-code.md              recipes: adding an endpoint, a domain concept, a provider, a table
Dockerfile                       the Switchyard image (build, tests, run stages; about 17 MB)
```

New code follows the layered layout in [CONTRIBUTING.md](CONTRIBUTING.md#3-where-code-goes); folders are added when the first code needs them.

## Security

Switchyard never stores or logs prompt or completion text. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Every change goes through a pull request with one approval and all CI checks passing.

## License

[Apache License 2.0](LICENSE)
