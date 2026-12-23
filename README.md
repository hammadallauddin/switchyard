# Switchyard

**A self-hosted LLM traffic control plane.** Switchyard sits between your applications and LLM providers (Google Gemini first, any other provider by config) and gives every team its own API key, rate limit and monthly budget, fails over between providers and keys without the application noticing, and reports exactly what each team spends.

[![Quality checks](https://github.com/hammadallauddin/switchyard/actions/workflows/quality-checks.yml/badge.svg)](https://github.com/hammadallauddin/switchyard/actions/workflows/quality-checks.yml)
[![Quality Gate](https://sonarcloud.io/api/project_badges/measure?project=hammadallauddin_switchyard&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=hammadallauddin_switchyard)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=hammadallauddin_switchyard&metric=coverage)](https://sonarcloud.io/summary/new_code?id=hammadallauddin_switchyard)
[![Go](https://img.shields.io/github/go-mod/go-version/hammadallauddin/switchyard)](go.mod)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

> **Status:** feature-complete for its first release: every feature below is built and proven by a scenario test. See the [roadmap](#roadmap) for what comes next.

**Owner:** [@hammadallauddin](https://github.com/hammadallauddin)

### What is built

| Built |
|---|
| `internal/platform`: config loading, secrets that never print, structured logging with redaction, health checks, graceful HTTP shutdown |
| Provider layer: a provider-neutral chat model, a provider factory, and Gemini, OpenAI-compatible and Anthropic adapters, each answering whole or streamed |
| The gateway: OpenAI-compatible `/v1/chat/completions` (whole or streamed) over one model chain, with retries, backoff, fallback and circuit breakers; Swagger docs generated from code |
| The control plane: an admin API (`/admin/v1`, bearer token, lockout and audit) for teams, their limits and budgets, and API keys (stored as hashes), in PostgreSQL; domain events relayed to Kafka through an outbox |
| Gateway policy: team API keys (an in-memory snapshot reloaded on change events), per-team rate limits and monthly budgets shared through Valkey, with a degraded mode when Valkey is down, and a usage event per call on Kafka |
| The ledger: every usage event read from Kafka into PostgreSQL (once each, by event ID), daily spend totals per team and model, spend reports on the admin API, budgets reseeded from it, raw events kept 90 days |
| The admin console (`/console/`): teams, their limits and budgets, API keys (shown once, revoked after a confirmation), this month's spend against each budget, and spend reports |
| Observability: Prometheus metrics, OpenTelemetry traces (across Kafka) and logs over OTLP; Grafana dashboards, two SLOs with burn-rate alerts, a runbook per alert; pprof on a debug port |
| A local Docker Compose stack: two service replicas and the console behind an nginx edge, PostgreSQL, Kafka, Valkey, and Prometheus, Loki, Tempo and Grafana with exporters; backup and restore scripts |
| The service binary (`cmd/service`): one config file per profile, a mock LLM provider with fault injection, e2e and YAML acceptance tests, a 17 MB image |
| CI: lint, unit and e2e tests (Go and console, Playwright in a browser), SonarQube quality gate (≥ 80% coverage), image, secret, dependency and code security scans |
| Proof: a scenario test per feature and failure mode, and a load and chaos test with [measured results](tests/load/README.md) |
| Local options: a local model through Ollama first in the chain, TLS at the edge, and a failover demo |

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

Each feature is proven by an end-to-end scenario test (`cmd/service`, `make test-e2e`) against the real service, PostgreSQL, Kafka and Valkey, with a fake provider injecting the faults:

| Feature | Fixes | Scenario test |
|---|---|---|
| Automatic failover across keys and providers | P1, P7 | `TestScenario_S1_QuotaFallsBackWithoutClientErrors` |
| Per-team monthly budgets, enforced before each call | P2 | `TestScenario_S2_RunawayJobStoppedAtBudget` |
| Per-team rate limits | P3 | `TestScenario_S3_NoisyNeighbourIsolated` |
| Instant key revocation across all gateways | P4 | `TestScenario_S4_KeyRevokedAcrossReplicas` |
| Clean errors when a stream breaks mid-answer | P7 | `TestScenario_S5_MidStreamFailureEndsCleanly` |
| Spend reports by team, model and day | P5 | `TestScenario_S6_FinanceReport` |
| New providers by config (factory pattern) | P6 | `TestScenario_S7_NewProviderByConfig` |
| Bounded failure when every provider is down | P7 | `TestScenario_S8_AllProvidersDown502` |

And the failure modes around them: Valkey down (`TestScenario_RedisOutageBudgetDegraded`), a replica stopped with calls in flight (`TestScenario_GracefulShutdownDropsNothing`) and keys that expire (`TestScenario_ExpiredKeyRejected`).

## Tech stack

| Area | Choice |
|---|---|
| Language | Go 1.27, one module |
| HTTP | standard library `net/http` (`ServeMux` method patterns) |
| Logging | `log/slog`, JSON, with secret redaction |
| Config | YAML (`go.yaml.in/yaml/v3`), unknown keys rejected |
| Data | PostgreSQL (pgx, sqlc, goose), Kafka (franz-go; `apache/kafka-native` locally), Valkey (go-redis) |
| Console | React 19, TypeScript (strict), Vite, TanStack Query, React Router, Tailwind; Vitest, Testing Library, Playwright |
| Edge | nginx |
| Observability | Prometheus (`client_golang`), OpenTelemetry (traces and logs over OTLP/HTTP), Loki, Tempo, Grafana |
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

You need Go 1.27, `make` (Windows: `winget install ezwinports.make`, or WSL) and [golangci-lint](https://golangci-lint.run/welcome/install/) v2. Working on the console also needs Node 24.

```sh
git clone git@github.com:hammadallauddin/switchyard.git
cd switchyard
make all

# Run the local stack in Docker Compose: two service replicas behind an
# nginx edge on :8080 (the console at /console/), PostgreSQL, Kafka, Valkey,
# and Grafana on :3000.
# .env (git-ignored) holds GEMINI_API_KEY=<your key>; Gemini's free tier is enough.
# Passwords and the admin token are generated into deploy/secrets/.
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

Two variants of the stack:

```sh
make up-local-llm   # Ollama first in the chain (a small local model), Gemini behind it
make up-tls         # TLS at the edge on https://localhost:8443 (mkcert if installed, else self-signed)
```

### Demo: failover

With `make up-local-llm` running, `scripts/demo/failover.sh` calls the gateway, stops Ollama, calls again, and starts it:

```text
1. Ollama up     : answered by ollama in 1s
2. Ollama stopped: answered by gemini in 9s
3. Ollama back   : answered by ollama in 3s
```

The client sends the same request every time and never sees an error; the `X-Switchyard-Provider` header says who answered. The second call is slower because it first tries Ollama, which is gone, before the chain moves on to Gemini. The scenario tests prove the same for quotas, outages and broken streams (see [Features](#features)).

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

### The admin console

<http://localhost:8080/console/> after `make up`. Sign in with the admin token (`deploy/secrets/admin_token`); the console keeps it in this browser tab only (`sessionStorage`) until you sign out or close the tab.

- **Overview**: this month's spend, requests and tokens, and each team's spend against its budget, flagged over 80% and over budget.
- **Teams**: create a team; open one to change its rate limit and budget, archive it, and issue and revoke its keys. A new key is shown once, with a copy button; the console never stores it.
- **Reports**: spend and tokens per team, model or day over any period, with a total row.

The console is static files served by its own nginx container; the edge sends `/console/` to it and `/admin/` to the service, so the console calls the API on its own origin and its Content Security Policy allows nothing else. To work on it with live reload against the local stack:

```sh
cd web/console
npm ci
npm run dev        # http://localhost:5173/console/, /admin proxied to :8080
```

`npm run gen:api` regenerates `src/api/schema.d.ts` from `api/openapi/switchyard.json` after `make docs`; CI fails if it is out of date.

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

## Observability

The local stack runs Prometheus, Loki, Tempo and Grafana next to the service. The service sends traces and logs over OTLP straight to Tempo and Loki, and Prometheus scrapes `/metrics` from every replica and from the exporters (PostgreSQL, Valkey, Kafka, cAdvisor). There is no collector. Seven days of each are kept.

| What | Where |
|---|---|
| Grafana: dashboards, Explore, alerts | <http://localhost:3000>: user `admin`, password in `deploy/secrets/grafana_admin_password` |
| Prometheus | <http://localhost:9090> |
| `/metrics` | each replica's API port, inside the network only (the edge answers 404) |
| pprof | each replica's `server.debug_port` (6060), inside the network only (below) |

**Dashboards** (folder *Switchyard*): **overview** (SLOs, traffic, warnings and errors from the logs), **gateway** (calls by team, provider latency and attempts, fallbacks, breakers, tokens, spend, refusals), **control plane** (admin API, outbox, key snapshots), **ledger** (consumer lag, stored events, store time, retention) and **infrastructure** (containers, PostgreSQL, Valkey, Kafka, the Go runtime).

**Following one request.** Every signal carries the trace ID. A dot (exemplar) on a latency panel opens that request's trace in Tempo. The trace shows the request (`POST /v1/chat/completions`, with the calling team as `switchyard.team`), each provider attempt (`chat <model>`, with the provider, retry number, response model, token counts and, on failure, `error.type`), providers skipped for an open breaker (events on the request) and the ledger storing its usage event (`process switchyard.usage.v1`), joined across Kafka. From a span, *Logs for this span* opens its log lines in Loki, and a log line's *Open trace* goes back. A caller that sends a W3C `traceparent` header gets its own trace continued. No span or log line holds prompt or completion text.

**Metrics.** All are prefixed `switchyard_`. Team labels are the team's slug and route labels the route pattern (never a raw path).

| Area | Metrics |
|---|---|
| HTTP, every request | `http_requests_total{route,method,status}`, `http_request_duration_seconds{route,method}`, `inflight_requests` |
| Gateway | `gateway_overhead_seconds` (time outside the router: key check, rate limit, budget, encoding), `requests_total{team,provider,model,status}`, `request_duration_seconds{provider}`, `tokens_total{team,provider,direction}`, `cost_micros_total{team,provider}`, `provider_attempts_total{provider,outcome}`, `fallbacks_total{from,to}`, `breaker_state{provider}` |
| Refusals and budgets | `ratelimit_rejections_total{team}`, `ratelimit_errors_total`, `budget_rejections_total{team,reason}`, `budget_used_ratio{team}` (this month, spent or reserved), `budget_degraded` |
| Keys and events | `policy_active_keys`, `policy_snapshot_age_seconds`, `outbox_events_published_total`, `outbox_publish_failures_total`, `usage_events_dropped_total`, `admin_auth_failures_total` |
| Ledger | `ledger_events_total{result}` (inserted, duplicate, invalid), `ledger_store_errors_total`, `ledger_store_duration_seconds`, `ledger_retention_deleted_total`, `ledger_retention_runs_total{result}` |

Kafka consumer lag comes from kafka-exporter (`kafka_consumergroup_lag{consumergroup="switchyard-ledger"}`). Recording rules in `deploy/prometheus/rules/` precompute what dashboards and alerts read.

**SLOs**, over 30 days, on `POST /v1/chat/completions`:

| SLO | Objective | Bad event |
|---|---|---|
| Availability | 99.9% | an answer with a 5xx status (a 429 from a rate limit or budget is a good answer) |
| Gateway overhead | 99% | a served request that spent over 10ms in the gateway itself |

Each is alerted on by burn rate (how fast the error budget is being spent): above 14.4 over both 1h and 5m pages (the month's budget gone in 2 days), above 6 over both 6h and 30m warns. `make check-observability` unit-tests these rules with promtool.

**Alerts** are Grafana's (`deploy/grafana/provisioning/alerting/`): the SLO burns, a replica down, a container restarting, an open breaker, a team at 80% and 100% of its budget, the budget store degraded, dropped usage events, ledger lag and store errors, outbox failures, a stale key snapshot, admin login failures, failed retention and PostgreSQL, Valkey or Kafka down. Each links its runbook below. They all go to one webhook:

```sh
ALERT_WEBHOOK_URL=https://hooks.example.com/... make up   # Slack, PagerDuty, Opsgenie and most chat tools take a webhook
```

Without it, alerts still show under *Alerting* in Grafana, and sending them fails.

**Profiling.** pprof is on `server.debug_port`, never published. From the Compose network:

```sh
MSYS_NO_PATHCONV=1 docker run --rm --network switchyard_default -v "$PWD:/out" curlimages/curl:8.24.0 \
  -so /out/heap.pprof http://switchyard:6060/debug/pprof/heap
go tool pprof -http=:8081 heap.pprof
```

**Configuration.** `telemetry.traces_url` and `telemetry.logs_url` are full OTLP/HTTP URLs. Leave one empty to turn that signal off; the test profile turns both off. `server.debug_port: 0` turns pprof off.

## Runbooks

Each alert links here. Open the dashboard named in each runbook, then use traces and logs to go from the symptom to the cause. Commands assume the local stack (`docker compose -f deploy/compose.yaml ...`, shortened to `compose`).

### Switchyard down

A replica has not answered Prometheus for 2 minutes. The other replica keeps serving.

1. `compose ps switchyard` and `compose logs --tail=100 switchyard`: a crash, a config error (the service logs which file it loaded and why it stopped), or an out-of-memory kill (memory on the *infrastructure* dashboard against the 256 MB limit).
2. A replica that runs but is not ready answers `GET /ready` with 503 until its database is reachable and its first key snapshot is loaded. Check PostgreSQL ([Dependency down](#dependency-down)).
3. Fix the cause, then `compose up -d switchyard`.

### Error budget burn

Too many chat requests end in a 5xx. Fast burn pages, slow burn warns.

1. *Overview*: which status codes. *Gateway*: attempts by provider and outcome, and breaker states.
2. Open a failing request's trace from a latency exemplar, or search Tempo for `{ status = error }`. Each attempt's `error.type` holds the provider's status, `timeout` or `_OTHER`.
3. Usual causes: every chain entry failing (a provider outage or exhausted quota: add or reorder entries in the `model:` chain), `budget_unavailable` while Valkey is down ([Budget store degraded](#budget-store-degraded)), or no key snapshot yet on a new replica.

### Gateway overhead

Too many served requests spend over 10ms in the gateway itself (key check, rate limit, budget, encoding), not counting the provider's time.

1. *Gateway*: overhead p50 and p99. Open a slow one's trace: the request span minus its attempt spans is the overhead.
2. Valkey is on the path of every call (rate limit and budget). Check its latency and memory on *infrastructure*.
3. CPU throttling (CPU against the limit of 1 per replica) or long GC pauses (*infrastructure*, Go runtime). Add a replica, or raise the CPU limit.

### Container restarting

A container restarted at least twice in 15 minutes. Every service restarts by itself unless it was stopped, so a crash loop shows up here and not as a stopped container.

1. `compose ps` shows which one, and `compose logs --tail=200 <service>` shows why it exits. For an out-of-memory kill, compare memory on *infrastructure* with the service's `mem_limit`.
2. Fix the cause. For a Switchyard replica, that is usually a config error or an unreachable dependency at startup.

### Team budget nearly spent

A team has spent or reserved over 80% of its monthly budget. This is an early warning for its owners: calls still work.

1. *Gateway*: budget used by team, and spend per hour by team, show how fast it is going. `GET /admin/v1/spend/month-to-date?team=<id>` gives the exact figure.
2. If the spending is expected, raise the budget with `PATCH /admin/v1/teams/{id}`. Otherwise find the caller from the team's keys (`GET /admin/v1/keys/last-used`).

### Team budget spent

A team has reached its monthly budget. Its calls are refused with 429 `budget_exceeded` until the month ends (UTC) or its budget is raised.

1. As in [Team budget nearly spent](#team-budget-nearly-spent). A raised budget applies to the next call.

### Provider breaker open

A provider instance's breaker has been open for over a minute: it failed 5 calls in a row with retryable errors, so its traffic goes to the next chain entry. Every 30 seconds one trial call is let through.

1. *Gateway*: that provider's attempts by outcome. In its attempt spans, `error.type` 429 means quota and 5xx means the provider is failing.
2. Check the provider's status page, and the key's quota (Gemini's free tier runs out).
3. It closes by itself after a successful trial. If it stays open, rotate the key or move the entry down the chain.

### Budget store degraded

A replica cannot reach Valkey. Rate limits let calls through, and budgets are enforced from the replica's share of what each team had left. A team whose spend is unknown is refused with 503 `budget_unavailable`.

1. [Dependency down](#dependency-down) for Valkey: `compose ps valkey`, `compose logs valkey`.
2. Once Valkey is back, the replicas use it again on the next call. A team's month counter missing from Valkey is seeded from the ledger.

### Usage events dropped

Usage events did not reach Kafka: the client's buffer was full (an error log line) or an event was invalid (a warning). Each drop is logged as `usage event dropped` with the request ID. Dropped calls are missing from the ledger and spend reports, though their cost was charged to the team's budget in Valkey.

1. Kafka first ([Dependency down](#dependency-down)). In Loki: `{service_name="switchyard"} |= "usage event dropped"`.
2. Dropped events cannot be replayed. Note the time range for whoever reads that month's reports.

### Ledger lag

The ledger has been over 1,000 usage events behind for 5 minutes. Spend reports lag behind real use, but budgets do not, because they are enforced in Valkey.

1. *Ledger*: store errors and store duration. A failing store retries the same event and the lag grows ([Ledger store errors](#ledger-store-errors)).
2. No store errors but still behind: a traffic spike. The replicas share the topic's 3 partitions, so at most 3 consumers help.

### Ledger store errors

The ledger cannot write usage events to PostgreSQL. It retries each event with backoff and never skips one, so nothing is lost while it waits.

1. [Dependency down](#dependency-down) for PostgreSQL. Check connections and transactions on *infrastructure*.
2. In Loki: `{service_name="switchyard"} |= "usage event not stored"` gives the error.

### Outbox publish failures

Domain events (team and key changes) are not reaching Kafka. They stay in the outbox table and are retried, so none are lost. Gateways still reload keys every 30 seconds, so changes take effect within that time instead of about a second.

1. Kafka ([Dependency down](#dependency-down)). The relay resumes by itself.

### Key snapshot stale

A replica has not reloaded its team keys for over 2 minutes (it reloads on every change and every 30 seconds). It keeps serving its last snapshot, so **keys revoked since then still work on that replica**.

1. In Loki: `{service_name="switchyard"} |= "access snapshot reload failed"` gives the error. Usually PostgreSQL is down ([Dependency down](#dependency-down)).
2. If a revocation must take effect now, stop that replica (`compose stop` or scale down) until it can reload.

### Admin auth failures

Over 20 failed admin logins in 5 minutes: a misconfigured client or someone guessing the token. Each client IP is locked out after `controlplane.admin_max_failures` failures, and every failure is audited in PostgreSQL.

1. In Loki: `{service_name="switchyard"} |= "admin login failed"` gives the `client_ip`.
2. A known client: fix its token. Otherwise block the address at the edge, and rotate the admin token: replace `deploy/secrets/admin_token`, then `compose up -d --force-recreate switchyard`.

### Retention failed

The daily deletion of raw usage events older than `ledger.retention.keep` failed. Nothing is lost. Old events just stay longer.

1. In Loki: `{service_name="switchyard"} |= "usage retention failed"` gives the error. Usually PostgreSQL.
2. It runs again at the next interval and when a replica starts.

### Dependency down

PostgreSQL, Valkey or Kafka, or its exporter, is not answering.

| Down | Effect |
|---|---|
| PostgreSQL | admin API errors; key reloads fail (snapshots kept); the ledger waits and lags; replicas report not ready |
| Valkey | rate limits let calls through; budgets degraded ([Budget store degraded](#budget-store-degraded)) |
| Kafka | usage events buffer, then drop; outbox and key-change events wait; the ledger stops |

1. `compose ps` and `compose logs --tail=100 <postgres|valkey|kafka>`. If only the exporter is down (`up{job="postgres"}` is 0 but the database answers), restart the exporter.
2. `compose up -d <service>`. The service reconnects by itself. For PostgreSQL data loss, see [Backup and restore](#backup-and-restore).

## Testing

| Level | Command | Needs Docker |
|---|---|---|
| Lint | `make lint` | no |
| Unit | `make test` | no |
| Integration | `make test-integration` | yes |
| End to end (the service against the mock provider), the scenario tests included | `make test-e2e` | yes |
| Load and chaos: two replicas at 200 calls/s for 5 minutes, a provider outage and a replica restart ([results](tests/load/README.md)) | `make test-load` | yes |
| Acceptance (YAML, pytest + Tavern) against a running service | `make test-acceptance ENV=local` | yes |
| Acceptance coverage: every documented response code has an acceptance test (nothing runs) | `make acceptance-coverage` | no |
| Coverage (fails under 80%) | `make cover` | no |
| Prometheus config and SLO rule tests (promtool) | `make check-observability` | yes |
| Console: install, lint, Prettier, typecheck, generated API types up to date | `make console-check` | no |
| Console unit tests (Vitest, Testing Library; fails under 80%) | `make console-test` | no |
| Console in a browser (Playwright) on the production build, admin API faked | `make console-e2e` | no |
| The same against a running stack, Swagger UI included | `make console-e2e CONSOLE_URL=http://localhost:8080/console/ ADMIN_TOKEN=$(cat deploy/secrets/admin_token)` | yes |
| Everything a Go PR needs (the Go checks above that don't need Docker) | `make all` | no |
| Unit tests with the race detector, in a container | `docker build --target tests .` | yes |

`make test RACE=-race` turns on the race detector, which needs a C compiler; CI always uses it, and the Docker `tests` stage runs it on any machine.

### Measured results

From `make test-load` on a laptop ([method and details](tests/load/README.md)): two replicas, 200 calls/s for 5 minutes (one in five streamed), the primary provider down for a minute and a replica restarted.

| Measure | Result |
|---|---|
| Calls answered, chaos included | 59,722 of 59,722 |
| Gateway overhead p50 / p95 / p99 | 4.2 / 8.6 / 24.7 ms |
| Key revocation reaching every replica (`TestScenario_S4`) | 74 ms |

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
internal/infra/metrics/          Prometheus metrics: implements the observers app and rest declare
internal/integrations/anthropic/ Anthropic Messages adapter
internal/integrations/gemini/    Google Gemini adapter
internal/integrations/openaicompat/  OpenAI and OpenAI-compatible adapter
internal/mock/llm/               the stand-in provider: fake APIs, request counts, fault injection (mock servers live under internal/mock/)
internal/platform/               shared plumbing: config, secrets, logging, telemetry, health, graceful shutdown
resources/config/                one config file per profile: configuration-<profile>.yaml
resources/database/              migrations and sqlc queries
resources/schemas/               JSON Schemas of the Kafka events
web/console/                     the admin console (React, TypeScript); src/api/ holds the API client and generated types
deploy/                          Docker Compose (with local-llm and tls overrides), nginx (edge and console) and their Dockerfiles; Prometheus, Loki, Tempo and Grafana config
scripts/ops/                     database backup and restore
scripts/demo/                    the failover demo (make up-local-llm)
tests/acceptance/                YAML acceptance tests and their per-environment configs
tests/load/                      the load and chaos test's method and measured results (the test is cmd/service/load_test.go)
docs/adding-code.md              recipes: adding an endpoint, a domain concept, a provider, a table
Dockerfile                       the Switchyard image (build, tests, run stages; about 17 MB)
```

New code follows the layered layout in [CONTRIBUTING.md](CONTRIBUTING.md#3-where-code-goes); folders are added when the first code needs them.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `make up` fails on `.env`, or the replicas exit at startup naming `GEMINI_API_KEY` | `.env` is missing or has no key. Create it with `GEMINI_API_KEY=<your key>` and run `make up` again. |
| 401 `invalid_api_key` right after creating a key | The replicas reload keys within about a second; retry. If it persists, the key was revoked or has expired. |
| 429 `rate_limit_exceeded` | The team's `rps` and `burst` are too low for its traffic; raise them on the admin API or in the console. |
| 429 `budget_exceeded` | The team spent its monthly budget. Raise `budget_micros`, or wait for the next UTC month. |
| 429 `edge_rate_limited` | One client address sent more than 50 calls a second; the edge refused them before any replica saw them. |
| 503 `budget_unavailable` | Valkey is down and this replica does not know the team's month yet. Bring Valkey back (`docker compose -f deploy/compose.yaml start valkey`); known teams keep working meanwhile. |
| 502 with `attempts` listed | Every chain entry failed. Each attempt names its provider, model and the status it got: 429 for a quota, 5xx for an outage, 401 or 403 for a bad key. |
| The console asks for the admin token again | The admin API answered 401: the token changed, or `deploy/secrets/admin_token` was regenerated. Sign in with the current one. |
| The edge answers 404 after a config change | Its config is bind-mounted: recreate it (`docker compose -f deploy/compose.yaml up -d --force-recreate edge`). |
| `make up-local-llm` answers from Gemini only | The model is still downloading, or Ollama is out of memory (2 GB). `docker compose -f deploy/compose.yaml -f deploy/compose.local-llm.yaml logs ollama`. |
| `curl https://localhost:8443` fails the certificate check | The certificate is self-signed: install mkcert and delete `deploy/certs/`, or pass `--cacert deploy/certs/edge.pem`. |

## Design decisions

- **One binary, many replicas.** Every replica is the same `cmd/service`; state that must be shared (rate limits, spend) lives in Valkey, and everything durable in PostgreSQL. Replicas are added or stopped with no coordination.
- **Budgets are reserved before the call, settled after.** A call reserves its worst-case cost (its `max_tokens` at the dearest price in the chain) and settles at its real cost, so concurrent calls can never overspend a budget, only briefly under-use it.
- **Degraded, not down, when Valkey fails.** Each replica keeps spending from its share of what was left (`1/gateway_replicas`) for teams it has seen this month, and refuses teams it has not: a bounded overspend is better than an outage, an unbounded one is not.
- **An outbox, not dual writes.** Admin changes and their events are written in one PostgreSQL transaction and relayed to Kafka, so a key revocation can never be saved without its event (or the other way round).
- **Events in, ledger by event ID.** Usage events go to Kafka and are written to the ledger once each, by event ID, so a redelivery or a replayed partition never charges twice.
- **No fallback once a stream has started.** A provider that fails mid-stream ends the client's stream with an error event and `[DONE]`; splicing a second provider's answer onto the first would hand the client text that no model wrote.
- **Providers by config.** Each provider type is an adapter behind one port, chosen by a factory from `type:` in the config; a new OpenAI-compatible endpoint needs no code.
- **Prompts and completions are never stored or logged.** Only token counts, costs and IDs leave the request.
- **Lightweight dependencies.** The standard library's HTTP server and router, pgx and sqlc, franz-go, valkey-go and the OpenTelemetry SDK; no web framework, ORM or DI container.

## Roadmap

- **TPM limits:** tokens per minute beside requests per second.
- **Semantic cache:** answer repeated prompts from a cache, per team and opt-in.
- **SSO for the console:** OIDC sign-in in place of the shared admin token, with per-user audit.
- **Helm chart:** the stack on Kubernetes, with the same probes and secrets.
- **More providers:** native adapters beyond the OpenAI-compatible one (Bedrock, Vertex).

## Security

Switchyard never stores or logs prompt or completion text. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Every change goes through a pull request with one approval and all CI checks passing.

## License

[Apache License 2.0](LICENSE)
