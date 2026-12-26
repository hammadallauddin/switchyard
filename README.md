# Switchyard

**A self-hosted LLM traffic control plane.** Switchyard sits between your applications and LLM providers (Google Gemini first, any other provider by config). It gives every team its own API key, rate limit and monthly budget, and fails over between providers and keys without the application noticing. It also reports exactly what each team spends.

[![Quality checks](https://github.com/switchyard-hq/switchyard/actions/workflows/quality-checks.yml/badge.svg)](https://github.com/switchyard-hq/switchyard/actions/workflows/quality-checks.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

> **Status:** feature-complete for its first release, and split into four services. Every feature below is proven by a scenario test in the service that owns it. See the [roadmap](#roadmap) for what comes next.

**Owner:** [@hammadallauddin](https://github.com/hammadallauddin)

This is the umbrella repo. It holds what the services share: the contracts between them, the local stack that runs them together (Compose, the nginx edge, PostgreSQL, Kafka, Valkey, Prometheus, Loki, Tempo and Grafana), the acceptance tests that call the whole system through the edge, and the ops scripts. Each service lives in its own repo and builds, tests and ships on its own.

## Architecture

```text
                     ┌───────────── edge (nginx, :8080) ─────────────┐
 apps        /v1/ ──▶│──▶ llm-gateway ×2                              │
 operators /admin/ ─▶│──▶ team-manager (teams, keys)                  │
                     │──▶ usage-ledger (spend, reports, last use)     │
 browser /console/ ─▶│──▶ admin-console                               │
                     └────────────────────────────────────────────────┘

 llm-gateway ── GET /internal/v1/key-snapshot ───────────▶ team-manager ──▶ PostgreSQL (team_manager)
 llm-gateway ── GET /internal/v1/teams/{id}/month-spend ─▶ usage-ledger ──▶ PostgreSQL (usage_ledger)
 llm-gateway ──▶ Valkey (rate-limit buckets, budget counters)
 llm-gateway ── Kafka switchyard.usage.v1 ───────────────▶ usage-ledger
 team-manager ─ Kafka switchyard.tenancy.v1 (outbox) ────▶ llm-gateway (reload keys now)
```

| Repo | What it owns | Talks to |
|---|---|---|
| [llm-gateway](https://github.com/switchyard-hq/llm-gateway) | `/v1/chat/completions`: team keys, rate limits, budgets, the model chain with retries, fallback and breakers; a usage event per call | team-manager and usage-ledger (internal APIs), Valkey, Kafka |
| [team-manager](https://github.com/switchyard-hq/team-manager) | teams, their limits and budgets, API keys (hashed), the audit log; the admin API for them | its PostgreSQL database; Kafka (tenancy events, through an outbox) |
| [usage-ledger](https://github.com/switchyard-hq/usage-ledger) | every usage event, once each; daily totals; spend reports and keys' last use; each team's month-to-date spend | its PostgreSQL database; Kafka (reads usage events) |
| [admin-console](https://github.com/switchyard-hq/admin-console) | the operator's web app (React) | the admin APIs, through the edge |
| switchyard (this repo) | the contracts, the local stack, the acceptance tests, ops scripts | — |

The services talk only through the contracts in [`contracts/`](contracts/README.md): two Kafka events and two internal HTTP APIs, behind a shared service token. Each owns its data, and no service reads another's database. The edge answers 404 for `/internal/`.

## Why Switchyard

Kestrel Commerce, a mid-sized online retailer, runs three teams on Gemini:

- **support-assist**: a customer-support copilot.
- **catalog-search**: query rewriting for product search.
- **insights**: nightly review summaries.

Every team calls Gemini directly with shared keys, and that causes real problems:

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

Each feature is proven by an end-to-end scenario test in the service that owns it. The tests run against the real service, PostgreSQL, Kafka and Valkey, with fakes for the provider and the neighbouring services:

| Feature | Fixes | Scenario test |
|---|---|---|
| Automatic failover across keys and providers | P1, P7 | llm-gateway `TestScenario_S1_QuotaFallsBackWithoutClientErrors` |
| Per-team monthly budgets, enforced before each call | P2 | llm-gateway `TestScenario_S2_RunawayJobStoppedAtBudget` |
| Per-team rate limits | P3 | llm-gateway `TestScenario_S3_NoisyNeighbourIsolated` |
| Instant key revocation across all gateways | P4 | llm-gateway `TestScenario_S4_KeyRevokedAcrossReplicas` |
| Clean errors when a stream breaks mid-answer | P7 | llm-gateway `TestScenario_S5_MidStreamFailureEndsCleanly` |
| Spend reports by team, model and day | P5 | usage-ledger `TestSpendReports_FinanceSeesEveryCallOnce` |
| New providers by config (factory pattern) | P6 | llm-gateway `TestScenario_S7_NewProviderByConfig` |
| Bounded failure when every provider is down | P7 | llm-gateway `TestScenario_S8_AllProvidersDown502` |

The failure modes around them are tested too:

- Valkey down: `TestScenario_RedisOutageBudgetDegraded`.
- A replica stopped with calls in flight: `TestScenario_GracefulShutdownDropsNothing`.
- Keys that expire: `TestScenario_ExpiredKeyRejected`.
- team-manager down: `TestTeamKeys_LastSnapshotServesWhileTeamManagerIsDown`.
- usage-ledger down: `TestBudget_DegradedWhileUsageLedgerIsDown`.

This repo's acceptance tests then call the assembled system through the edge.

## Getting started

You need Docker (Docker Desktop on Windows and macOS), `git` and `make` (Windows: `winget install ezwinports.make`, or WSL). The stack builds each service from its repo, so clone them side by side:

```sh
mkdir switchyard-hq && cd switchyard-hq
git clone https://github.com/switchyard-hq/switchyard.git
cd switchyard
make repos     # clones llm-gateway, team-manager, usage-ledger and admin-console beside this repo
```

`make repos` also pulls those already cloned. To build from somewhere else, set `SWITCHYARD_REPOS` to the folder that holds them (an absolute path).

```sh
# No Gemini key: the mock provider answers every prompt the same way.
make up-mock-llm

# Or with Gemini: .env (git-ignored) holds GEMINI_API_KEY=<your key>;
# Gemini's free tier is enough.
make up        # make down stops either
```

Either brings up:

- the edge on :8080 (the console at `/console/`);
- two gateway replicas, team-manager and usage-ledger;
- PostgreSQL, Kafka and Valkey;
- Grafana on :3000.

Passwords, the admin token and the service token are generated into `deploy/secrets/`.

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

A new key works within about a second: team-manager publishes a tenancy event, and each gateway replica reloads its key snapshot.

Two more variants of the stack:

```sh
make up-local-llm   # Ollama first in the chain (a small local model), Gemini behind it
make up-tls         # TLS at the edge on https://localhost:8443 (mkcert if installed, else self-signed)
```

> **Upgrading a stack from before the split?** PostgreSQL creates the per-service databases only on an empty volume. Drop the old volumes once: `docker compose -f deploy/compose.yaml down -v`, then `make up`. This deletes the old data; back it up first if you need it.

### Demo: failover

With `make up-local-llm` running, `scripts/demo/failover.sh` calls the gateway, stops Ollama, calls again, and starts it:

```text
1. Ollama up     : answered by ollama in 1s
2. Ollama stopped: answered by gemini in 9s
3. Ollama back   : answered by ollama in 3s
```

The client sends the same request every time and never sees an error; the `X-Switchyard-Provider` header says who answered. The second call is slower because it first tries Ollama, which is gone, before the chain moves on to Gemini.

### What a call goes through

1. **Key**: the gateway hashes the bearer key and looks it up in its in-memory snapshot of team-manager's active keys. It answers 401 if the key is unknown, revoked or expired, and 503 before its first load.
2. **Rate limit**: the team's token bucket in Valkey, shared by every replica (429 with `Retry-After`). If Valkey is down, calls are let through.
3. **Budget**: the call's worst-case cost (the costliest chain entry at its output limit) is reserved against the team's month in Valkey (429 `budget_exceeded`).
   - A month counter missing from Valkey is first seeded from usage-ledger's record of the month.
   - If Valkey is down, each replica may spend its share of what was left. When nothing is known about the team, the call gets 503 `budget_unavailable`.
4. **Route**: the model chain, with retries, fallback and circuit breakers.
5. **Settle**: the reservation becomes the real cost of the entry that answered.
   - A stream settles when it ends; a broken stream is charged for what was delivered.
   - A usage event goes to Kafka topic `switchyard.usage.v1` ([contract](contracts/events/usage-event.v1.json)).
6. **Ledger**: usage-ledger, as the Kafka consumer group `switchyard-ledger`, stores each event in its database and adds it to the team's daily totals. A redelivered event, known by its `event_id`, is ignored.

### Spend reports

usage-ledger answers these through the edge. It records a call a moment after the call ends:

```sh
curl "localhost:8080/admin/v1/spend/month-to-date?team=$TEAM" -H "$ADMIN"                  # this month, or &month=2026-12
curl "localhost:8080/admin/v1/reports/spend?from=2026-12-01&to=2026-12-31&group_by=model" -H "$ADMIN"  # or team, day
curl localhost:8080/admin/v1/keys/last-used -H "$ADMIN"
```

Raw usage events are kept for `retention.keep` (90 days) and deleted daily; the daily totals are kept for good.

### The admin console

<http://localhost:8080/console/>. Sign in with the admin token (`deploy/secrets/admin_token`). The console keeps it in this browser tab only (`sessionStorage`) until you sign out or close the tab.

- **Overview**: this month's spend, requests and tokens, and each team's spend against its budget, flagged over 80% and over budget.
- **Teams**: create a team; open one to change its rate limit and budget, archive it, and issue and revoke its keys. A new key is shown once, with a copy button; the console never stores it.
- **Reports**: spend and tokens per team, model or day over any period, with a total row.

The console's own repo explains how to work on it with live reload against this stack.

### Routes at the edge

| Path | Service |
|---|---|
| `/v1/`, `/health`, `/ready`, `/docs`, `/openapi.yaml` | llm-gateway (its API docs are at <http://localhost:8080/docs>) |
| `/admin/v1/spend/`, `/admin/v1/reports/`, `/admin/v1/keys/last-used` | usage-ledger |
| the rest of `/admin/` (teams, keys, revoke) | team-manager |
| `/console/` | admin-console |
| `/internal/`, `/metrics` | nobody: 404 at the edge |

The edge also rate-limits each client address: 50 calls a second on `/v1/` and 10 on `/admin/`, with bursts.

### Backup and restore

Each service's database is backed up on its own:

```sh
scripts/ops/backup.sh      # backups/team_manager-<UTC>.dump and backups/usage_ledger-<UTC>.dump
docker compose -f deploy/compose.yaml stop team-manager    # no writes during the restore
scripts/ops/restore.sh backups/team_manager-20261227T141054Z.dump
docker compose -f deploy/compose.yaml start team-manager
```

The restore replaces that database's contents in one transaction. For usage-ledger, stop and start `usage-ledger` instead.

### Configuration

Each service has one config file per profile in its own repo, `resources/config/configuration-<profile>.yaml`:

- `local` runs this stack.
- llm-gateway also has `local-llm` and `mock-llm` profiles for the stack's variants.

Each file says at the top which environment it is for, and rejects unknown keys. A config file names the environment variable that holds each secret, never the secret.

### Secrets

Secrets never go in config files, images or git. Each service reads them at startup from the environment variables its config names, or from the files `<NAME>_FILE` points to.

| Secret | Used by | Local source |
|---|---|---|
| `GEMINI_API_KEY` | llm-gateway | the git-ignored `.env` (not needed with `make up-mock-llm`) |
| admin token | team-manager, usage-ledger | `deploy/secrets/admin_token` |
| service token (internal APIs) | all three Go services | `deploy/secrets/service_token` |
| database URLs, one role each | team-manager, usage-ledger | `deploy/secrets/<service>_database_url` |
| Valkey password, and its ACL with only a hash | llm-gateway, Valkey | `deploy/secrets/valkey_password`, `valkey_users.acl` |

`make secrets` (run by every `make up*`) generates the files in the git-ignored `deploy/secrets/` and mounts them as Compose secrets. In CI they come from GitHub Actions secrets. Deployed environments will use the platform's secret store.

## Observability

The local stack runs Prometheus, Loki, Tempo and Grafana next to the services, with no collector, and keeps seven days of each signal:

- Each service sends traces and logs over OTLP straight to Tempo and Loki, as its own `service.name`.
- Prometheus scrapes `/metrics` from every replica of every service (one job per service) and from the exporters: PostgreSQL, Valkey, Kafka and cAdvisor.

| What | Where |
|---|---|
| Grafana: dashboards, Explore, alerts | <http://localhost:3000>: user `admin`, password in `deploy/secrets/grafana_admin_password` |
| Prometheus | <http://localhost:9090> |
| `/metrics` | each service's API port, inside the network only (the edge answers 404) |
| pprof | each service's `server.debug_port` (6060), inside the network only (below) |

**Dashboards** (folder *Switchyard*):

| Dashboard | Shows |
|---|---|
| overview | SLOs, traffic, replicas up per service, warnings and errors from every service's logs |
| gateway | calls by team, provider latency and attempts, fallbacks, breakers, tokens, spend, refusals |
| control plane | team-manager's admin API and outbox, and the gateways' key snapshots |
| ledger | usage-ledger's consumer lag, stored events, store time, retention |
| infrastructure | containers, PostgreSQL, Valkey, Kafka, each service's Go runtime |

**Following one request.** Every signal carries the trace ID, and a trace crosses services:

- A dot (exemplar) on a latency panel opens that request's trace in Tempo.
- The trace shows the gateway's request span and each provider attempt. It continues across Kafka into usage-ledger storing the usage event (`process switchyard.usage.v1`).
- From a span, *Logs for this span* opens its log lines in Loki. A log line's *Open trace* goes back.
- No span or log line holds prompt or completion text.

**Metrics.** All are prefixed `switchyard_`. Every service exports `http_requests_total{route,method,status}`, `http_request_duration_seconds` and `inflight_requests`, and select by `job` for one service. The rest:

| Service | Metrics |
|---|---|
| llm-gateway | `gateway_overhead_seconds`, `requests_total{team,provider,model,status}`, `request_duration_seconds{provider}`, `tokens_total`, `provider_attempts_total{provider,outcome}`, `fallbacks_total`, `breaker_state{provider}`, `ratelimit_rejections_total`, `ratelimit_errors_total`, `budget_rejections_total{team,reason}`, `budget_used_ratio{team}`, `budget_degraded`, `policy_active_keys`, `policy_snapshot_age_seconds`, `usage_events_dropped_total` |
| team-manager | `outbox_events_published_total`, `outbox_publish_failures_total`, `admin_auth_failures_total` |
| usage-ledger | `cost_micros_total{team,provider}`, `ledger_events_total{result}`, `ledger_store_errors_total`, `ledger_store_duration_seconds`, `ledger_retention_deleted_total`, `ledger_retention_runs_total{result}`, `admin_auth_failures_total` |

Kafka consumer lag comes from kafka-exporter (`kafka_consumergroup_lag{consumergroup="switchyard-ledger"}`). Recording rules in `deploy/prometheus/rules/` precompute what dashboards and alerts read.

**SLOs**, over 30 days, on `POST /v1/chat/completions`:

| SLO | Objective | Bad event |
|---|---|---|
| Availability | 99.9% | an answer with a 5xx status (a 429 from a rate limit or budget is a good answer) |
| Gateway overhead | 99% | a served request that spent over 10ms in the gateway itself |

Each SLO is alerted on by burn rate, how fast the error budget is being spent:

- A burn rate above 14.4 over both 1h and 5m pages: the month's budget would be gone in 2 days.
- Above 6 over both 6h and 30m warns.

`make check-observability` unit-tests these rules with promtool.

**Alerts** are Grafana's (`deploy/grafana/provisioning/alerting/`). Each links its runbook below:

- the SLO burns;
- a service replica down, or a container restarting;
- an open provider breaker;
- a team at 80% and at 100% of its budget;
- the budget store degraded, or usage events dropped;
- ledger lag, or ledger store errors;
- outbox publish failures, or a stale key snapshot;
- admin login failures;
- failed retention;
- PostgreSQL, Valkey or Kafka down.

They all go to one webhook:

```sh
ALERT_WEBHOOK_URL=https://hooks.example.com/... make up   # Slack, PagerDuty, Opsgenie and most chat tools take a webhook
```

Without it, alerts still show under *Alerting* in Grafana, and sending them fails.

**Profiling.** pprof is on each service's `server.debug_port`, never published. From the Compose network, with the service's name:

```sh
MSYS_NO_PATHCONV=1 docker run --rm --network switchyard_default -v "$PWD:/out" curlimages/curl:8.24.0 \
  -so /out/heap.pprof http://llm-gateway:6060/debug/pprof/heap
go tool pprof -http=:8081 heap.pprof
```

## Runbooks

Each alert links here. Open the dashboard named in each runbook, then use traces and logs to go from the symptom to the cause. Commands assume the local stack (`docker compose -f deploy/compose.yaml ...`, shortened to `compose`). In Loki, `{service_name="llm-gateway"}` selects one service's logs.

### Switchyard down

A replica of llm-gateway, team-manager or usage-ledger has not answered Prometheus for 2 minutes. The alert names the service (`job`). The other gateway replica keeps serving.

1. Run `compose ps <service>` and `compose logs --tail=100 <service>`. Look for:
   - a crash;
   - a config error (each service logs which file it loaded and why it stopped);
   - an out-of-memory kill (memory on the *infrastructure* dashboard against its `mem_limit`).
2. A service that runs but is not ready answers `GET /ready` with 503:
   - team-manager and usage-ledger until their database is reachable ([Dependency down](#dependency-down));
   - a gateway until it has loaded its first key snapshot from team-manager.
3. Fix the cause, then `compose up -d <service>`.

### Error budget burn

Too many chat requests end in a 5xx. Fast burn pages, slow burn warns.

1. *Overview*: which status codes. *Gateway*: attempts by provider and outcome, and breaker states.
2. Open a failing request's trace from a latency exemplar, or search Tempo for `{ status = error }`. Each attempt's `error.type` holds the provider's status, `timeout` or `_OTHER`.
3. Usual causes:
   - Every chain entry failing: a provider outage or an exhausted quota. Add or reorder entries in the gateway's `model:` chain.
   - `budget_unavailable` while Valkey or usage-ledger is down ([Budget store degraded](#budget-store-degraded)).
   - A new replica that has no key snapshot yet because team-manager is down.

### Gateway overhead

Too many served requests spend over 10ms in the gateway itself (key check, rate limit, budget, encoding), not counting the provider's time.

1. *Gateway*: overhead p50 and p99. Open a slow one's trace: the request span minus its attempt spans is the overhead.
2. Valkey is on the path of every call (rate limit and budget). Check its latency and memory on *infrastructure*.
3. Look for CPU throttling (CPU against the limit of 1 per replica) or long GC pauses (*infrastructure*, Go runtime). Add a replica, or raise the CPU limit.

### Container restarting

A container restarted at least twice in 15 minutes. Every container restarts by itself unless it was stopped, so a crash loop shows up here, not as a stopped container.

1. `compose ps` shows which one, and `compose logs --tail=200 <service>` shows why it exits. For an out-of-memory kill, compare memory on *infrastructure* with the service's `mem_limit`.
2. Fix the cause. For a Switchyard service, that is usually a config error or a missing secret at startup.

### Team budget nearly spent

A team has spent or reserved over 80% of its monthly budget. This is an early warning for its owners: calls still work.

1. *Gateway*: budget used by team, and spend per hour by team, show how fast it is going. `GET /admin/v1/spend/month-to-date?team=<id>` gives the exact figure.
2. If the spending is expected, raise the budget with `PATCH /admin/v1/teams/{id}`. Otherwise find the caller from the team's keys (`GET /admin/v1/keys/last-used`).

### Team budget spent

A team has reached its monthly budget. Its calls are refused with 429 `budget_exceeded` until the month ends (UTC) or its budget is raised.

1. As in [Team budget nearly spent](#team-budget-nearly-spent). A raised budget applies once the gateways reload the team's keys, within about a second.

### Provider breaker open

A provider instance's breaker has been open for over a minute: it failed 5 calls in a row with retryable errors, so its traffic goes to the next chain entry. Every 30 seconds one trial call is let through.

1. *Gateway*: that provider's attempts by outcome. In its attempt spans, `error.type` 429 means quota and 5xx means the provider is failing.
2. Check the provider's status page, and the key's quota (Gemini's free tier runs out).
3. It closes by itself after a successful trial. If it stays open, rotate the key or move the entry down the chain.

### Budget store degraded

A gateway replica cannot reach Valkey, or cannot seed a team's month from usage-ledger:

- Rate limits let calls through.
- Budgets are enforced from the replica's share of what each team had left.
- A team whose spend is unknown is refused with 503 `budget_unavailable`.

1. Check Valkey ([Dependency down](#dependency-down)): `compose ps valkey`, `compose logs valkey`. Then check usage-ledger: `compose ps usage-ledger`.
2. Once both are back, the replicas use them again on the next call.

### Usage events dropped

Usage events did not reach Kafka. Either the gateway's buffer was full (an error log line), or an event was invalid (a warning). Dropped calls are missing from the ledger and spend reports, though their cost was charged to the team's budget in Valkey.

1. Check Kafka first ([Dependency down](#dependency-down)). In Loki: `{service_name="llm-gateway"} |= "usage event dropped"` gives each drop with its request ID.
2. Dropped events cannot be replayed. Note the time range for whoever reads that month's reports.

### Ledger lag

usage-ledger has been over 1,000 usage events behind for 5 minutes. Spend reports lag behind real use. Budgets do not, because the gateways enforce them in Valkey.

1. *Ledger*: store errors and store duration. A failing store retries the same event, and the lag grows ([Ledger store errors](#ledger-store-errors)).
2. No store errors but still behind: a traffic spike. Add usage-ledger replicas; the topic's 3 partitions allow up to 3 consumers.

### Ledger store errors

usage-ledger cannot write usage events to its database. It retries each event with backoff and never skips one, so nothing is lost while it waits.

1. Check PostgreSQL ([Dependency down](#dependency-down)), and connections and transactions on *infrastructure*.
2. In Loki: `{service_name="usage-ledger"} |= "usage event not stored"` gives the error.

### Outbox publish failures

team-manager's events (team and key changes) are not reaching Kafka. They stay in its outbox table and are retried, so none are lost. Gateways still reload keys every 30 seconds, so changes take effect within that time instead of about a second.

1. Check Kafka ([Dependency down](#dependency-down)). The relay resumes by itself.

### Key snapshot stale

A gateway replica has not reloaded its team keys for over 2 minutes. It reloads on every tenancy event and every 30 seconds. Meanwhile it keeps serving its last snapshot, so **keys revoked since then still work on that replica**.

1. In Loki: `{service_name="llm-gateway"} |= "access snapshot reload failed"` gives the error. Usually team-manager is down or its database is (`compose ps team-manager`), or the service tokens differ.
2. If a revocation must take effect now, stop that replica until it can reload.

### Admin auth failures

Over 20 failed admin logins in 5 minutes: a misconfigured client, or someone guessing the token. Each client IP is locked out after `admin_api.max_failures` failures, and every failure is audited.

1. In Loki: `{service_name=~"team-manager|usage-ledger"} |= "admin login failed"` gives the `client_ip`.
2. A known client: fix its token. Otherwise, block the address at the edge and rotate the admin token:
   - Replace `deploy/secrets/admin_token`.
   - Run `compose up -d --force-recreate team-manager usage-ledger`.

### Retention failed

usage-ledger's daily deletion of raw usage events older than `retention.keep` failed. Nothing is lost; old events just stay longer.

1. In Loki: `{service_name="usage-ledger"} |= "usage retention failed"` gives the error. Usually PostgreSQL.
2. It runs again at the next interval and when the service starts.

### Dependency down

PostgreSQL, Valkey or Kafka, or its exporter, is not answering.

| Down | Effect |
|---|---|
| PostgreSQL | admin API errors; team-manager and usage-ledger report not ready; gateways keep their last key snapshot; the ledger waits and lags |
| Valkey | rate limits let calls through; budgets degraded ([Budget store degraded](#budget-store-degraded)) |
| Kafka | usage events buffer, then drop; tenancy events wait in the outbox (keys reload every 30s instead); the ledger stops |

1. Run `compose ps` and `compose logs --tail=100 <postgres|valkey|kafka>`. If only the exporter is down (`up{job="postgres"}` is 0 but the database answers), restart the exporter.
2. Run `compose up -d <dependency>`. The services reconnect by themselves. For PostgreSQL data loss, see [Backup and restore](#backup-and-restore).

## Testing

Each service tests itself in its own repo, with unit, integration and end-to-end tests and its own CI and coverage gate:

- llm-gateway also has the load and chaos test and its measured results.
- admin-console has browser tests (Playwright).

This repo tests the assembled system:

| Level | Command | Needs Docker |
|---|---|---|
| Compose file with every override | `make check-deploy` | no |
| Prometheus config and SLO rule tests (promtool) | `make check-observability` | yes |
| Acceptance (YAML, pytest + Tavern) through the edge, the edge's routing included | `make up-mock-llm` (or `make up`), then `make test-acceptance` | yes |
| Everything a PR needs without a stack | `make all` | yes |

CI runs all of them. Its e2e job builds the whole stack from each service's `main` with the mock provider and runs the acceptance tests through the edge.

## Project structure

```text
contracts/                    the Kafka events and internal HTTP APIs between the services (canonical copies)
deploy/compose.yaml           the local stack: the four services, the edge, PostgreSQL, Kafka, Valkey, observability
deploy/compose.*.yaml         its variants: mock-llm, local-llm (Ollama), tls
deploy/nginx/                 the edge's config and its routes (edge-routes.conf)
deploy/docker/                the edge's Dockerfile
deploy/postgres/              creates each service's database and role on first start
deploy/prometheus/            scrape config, recording rules and their tests
deploy/grafana/               dashboards, data sources and alerts
deploy/loki/, deploy/tempo/   log and trace storage
scripts/ops/                  backup and restore, per database
scripts/demo/                 the failover demo (make up-local-llm)
tests/acceptance/             YAML acceptance tests through the edge, and their per-environment configs
docs/adding-code.md           where a change goes: which repo, and the recipes inside a service
```

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `make up` fails with `unable to prepare context` | The service repos are not cloned beside this one. Run `make repos`, or set `SWITCHYARD_REPOS`. |
| The gateways exit at startup naming `GEMINI_API_KEY` | `.env` is missing or has no key. Create it with `GEMINI_API_KEY=<your key>`, or use `make up-mock-llm`. |
| team-manager or usage-ledger exits: `password authentication failed`, or `database ... does not exist` | The PostgreSQL volume predates the per-service databases. Drop it once: `docker compose -f deploy/compose.yaml down -v`, then `make up`. |
| `/ready` stays 503 on the gateway | It has no key snapshot yet. Check that team-manager is up, and that both use the same `deploy/secrets/service_token`. |
| 401 `invalid_api_key` right after creating a key | The replicas reload keys within about a second; retry. If it persists, the key was revoked or has expired. |
| 429 `rate_limit_exceeded` | The team's `rps` and `burst` are too low for its traffic; raise them on the admin API or in the console. |
| 429 `budget_exceeded` | The team spent its monthly budget. Raise `budget_micros`, or wait for the next UTC month. |
| 429 `edge_rate_limited` | One client address went over the edge's rate limit, so the edge refused the calls before any service saw them. |
| 503 `budget_unavailable` | Valkey or usage-ledger is down and this replica does not know the team's month yet. Bring them back; known teams keep working meanwhile. |
| 502 with `attempts` listed | Every chain entry failed. Each attempt names its provider, model and the status it got: 429 for a quota, 5xx for an outage, 401 or 403 for a bad key. |
| The console asks for the admin token again | The admin API answered 401: the token changed, or `deploy/secrets/admin_token` was regenerated. Sign in with the current one. |
| The edge answers 404 or 502 after a config change | Its config is bind-mounted: recreate it (`docker compose -f deploy/compose.yaml up -d --force-recreate edge`). |
| `make up-local-llm` answers from Gemini only | The model is still downloading, or Ollama is out of memory (2 GB). `docker compose -f deploy/compose.yaml -f deploy/compose.local-llm.yaml logs ollama`. |
| `curl https://localhost:8443` fails the certificate check | The certificate is self-signed: install mkcert and delete `deploy/certs/`, or pass `--cacert deploy/certs/edge.pem`. |

## Design decisions

- **Services own their data.** team-manager's database holds teams and keys; usage-ledger's holds the ledger. A service learns another's data only through a contract: an internal API, or an event on Kafka. A schema change in one service never breaks another.
- **The gateway keeps working when its neighbours don't.** It serves from its last key snapshot while team-manager is down. While usage-ledger is down, it charges budgets against the counters already in Valkey. Calls stop only for what it cannot know.
- **Budgets are reserved before the call, settled after.** A call reserves its worst-case cost (its `max_tokens` at the dearest price in the chain) and settles at its real cost. Concurrent calls can never overspend a budget, only briefly under-use it.
- **Degraded, not down, when Valkey fails.** For teams it has seen this month, each replica keeps spending from its share of what was left (`1/gateway_replicas`). It refuses teams it has not seen. A bounded overspend is better than an outage; an unbounded one is not.
- **An outbox, not dual writes.** team-manager writes each change and its event in one transaction and relays the event to Kafka. A key revocation can never be saved without its event, or the other way round.
- **Events in, ledger by event ID.** Usage events are written to the ledger once each, by event ID, so a redelivery or a replayed partition never charges twice.
- **No fallback once a stream has started.** A provider that fails mid-stream ends the client's stream with an error event and `[DONE]`. Splicing a second provider's answer onto the first would hand the client text that no model wrote.
- **Providers by config.** Each provider type is an adapter behind one port, chosen by a factory from `type:` in the config. A new OpenAI-compatible endpoint needs no code.
- **Prompts and completions are never stored or logged.** Only token counts, costs and IDs leave the request.

## Roadmap

- **TPM limits:** tokens per minute beside requests per second.
- **Semantic cache:** answer repeated prompts from a cache, per team and opt-in.
- **SSO for the console:** OIDC sign-in in place of the shared admin token, with per-user audit.
- **Helm chart:** the stack on Kubernetes, with the same probes and secrets.
- **More providers:** native adapters beyond the OpenAI-compatible one (Bedrock, Vertex).

## Security

Switchyard never stores or logs prompt or completion text. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Every change goes through a pull request with all CI checks passing.

## License

[Apache License 2.0](LICENSE)
