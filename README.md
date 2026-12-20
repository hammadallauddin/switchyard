# Switchyard

**A self-hosted LLM traffic control plane.** Switchyard sits between your applications and LLM providers (Google Gemini first, any other provider by config) and gives every team its own API key, rate limit and monthly budget, fails over between providers and keys without the application noticing, and reports exactly what each team spends.

[![Quality checks](https://github.com/hammadallauddin/switchyard/actions/workflows/quality-checks.yml/badge.svg)](https://github.com/hammadallauddin/switchyard/actions/workflows/quality-checks.yml)
[![Quality Gate](https://sonarcloud.io/api/project_badges/measure?project=hammadallauddin_switchyard&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=hammadallauddin_switchyard)
[![Coverage](https://sonarcloud.io/api/project_badges/measure?project=hammadallauddin_switchyard&metric=coverage)](https://sonarcloud.io/summary/new_code?id=hammadallauddin_switchyard)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/hammadallauddin/switchyard/badge)](https://scorecard.dev/viewer/?uri=github.com/hammadallauddin/switchyard)
[![Go](https://img.shields.io/github/go-mod/go-version/hammadallauddin/switchyard)](go.mod)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

> **Status:** early development. This README describes only what is merged; sections are added as features land.

**Owner:** [@hammadallauddin](https://github.com/hammadallauddin) · **Readiness:** [Production Readiness Review](prr.md)

### Scope right now

| Built | Not built yet |
|---|---|
| `internal/platform`: config loading, secrets that never print, structured logging with redaction, health checks, graceful HTTP shutdown | Gateway, control plane, ledger, mock provider, console |
| CI: lint, unit and e2e tests, SonarQube quality gate (≥ 80% coverage), image, secret, dependency and code security scans | Observability stack, load and chaos tests |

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

## Getting started

You need Go 1.27, `make` (Windows: `winget install ezwinports.make`, or WSL) and [golangci-lint](https://golangci-lint.run/welcome/install/) v2.

```sh
git clone git@github.com:hammadallauddin/switchyard.git
cd switchyard
make all
```

## Testing

| Level | Command | Needs Docker |
|---|---|---|
| Lint | `make lint` | no |
| Unit | `make test` | no |
| Integration | `make test-integration` | yes |
| End to end | `make test-e2e` | yes |
| Coverage (fails under 80%) | `make cover` | no |
| Everything a PR needs | `make all` | no |

The race detector needs a C compiler. CI on Linux always runs with `-race`; on Windows without a compiler, `make test` runs without it and says so.

## Project structure

```text
internal/platform/   shared plumbing: config, secrets, logging, health, graceful shutdown
```

New code follows the layered layout in [CONTRIBUTING.md](CONTRIBUTING.md#structure-go); folders are added when the first code needs them.

## Security

Switchyard never stores or logs prompt or completion text. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Every change goes through a pull request with one approval and all CI checks passing.

## License

[Apache License 2.0](LICENSE)
