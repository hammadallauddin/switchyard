# Contributing to Switchyard

Switchyard is five repos in the [switchyard-hq](https://github.com/switchyard-hq) organisation: this umbrella repo and four services (llm-gateway, team-manager, usage-ledger, admin-console). They share the conventions below; [docs/adding-code.md](docs/adding-code.md) says which repo a change belongs in.

## 1. Set up

You need Git, `make` (Windows: `winget install ezwinports.make`, or WSL) and Docker. The Go services also need Go 1.27 and [golangci-lint](https://golangci-lint.run/welcome/install/) v2; admin-console needs Node 24. Scripts are POSIX shell; on Windows use Git Bash or WSL.

Clone the repos side by side; the local stack builds each service from its folder:

```sh
mkdir switchyard-hq && cd switchyard-hq
git clone https://github.com/switchyard-hq/switchyard.git
cd switchyard
make repos      # clones the four service repos beside this one
make all        # this repo's checks; each service repo has its own make all
```

`make help` lists every target, in each repo.

## 2. Make a change

1. Branch from `main`: `<type>/<short-description>`, type `feat`, `fix`, `chore`, `docs`, `test`, `ci`, `build` or `refactor` (e.g. `feat/gemini-streaming`). One feature per branch. A change across services is one PR per repo, contract first.
2. Write the code and its tests (see sections 3 and 4).
3. Run the repo's checks:
   - `make all` (in a service it fails if coverage is under 80%).
   - If you touched storage, messaging or wiring, also `make test-integration test-e2e` there (needs Docker).
   - To see the whole system, `make up-mock-llm` and `make test-acceptance` here.
4. Commit with [Conventional Commits](https://www.conventionalcommits.org/): `feat(gateway): stream responses`, `fix(budget): ...`.
5. Open a pull request and fill in the checklist. It merges when these checks pass, in every repo:

| Check | In a service | In this repo |
|---|---|---|
| `lint` | golangci-lint (ESLint, Prettier and tsc in admin-console), generated docs and types up to date, contract copies match | Compose with every override, ShellCheck |
| `unit-tests` | unit tests, with the race detector | the SLO rule tests (promtool) |
| `e2e-tests` | the service's e2e spec (Testcontainers; Playwright for the console) | the whole stack from each service's `main`, acceptance tests through the edge |
| `quality-gate` | SonarQube: coverage of at least 80%, no new bugs or vulnerabilities | SonarQube on the deploy config and scripts |
| `image-scan` | builds the image, Trivy scan | builds the edge image, Trivy scan |
| `secret-scan` | gitleaks over the history | gitleaks over the history |
| `vulnerability-scan` | govulncheck (`npm audit` in admin-console) | Trivy over `deploy/` for misconfigurations |
| `code-security-scan` | CodeQL | CodeQL over the workflows |

Nobody pushes to `main` directly; only the owner can bypass the rules. Fork PRs get no secrets, so the owner re-runs `quality-gate` from a branch.

These rules are the ruleset in `.github/rulesets/protect-main.json`. If you rename a required job, update that file in the same PR; after it merges, the owner applies it:

```sh
gh api -X PUT "repos/{owner}/{repo}/rulesets/$(gh api 'repos/{owner}/{repo}/rulesets' --jq '.[] | select(.name == "protect-main") | .id')" --input .github/rulesets/protect-main.json
```

On a new repository, create it once with `gh api -X POST 'repos/{owner}/{repo}/rulesets' --input .github/rulesets/protect-main.json`.

## 3. Where code goes in a Go service

Create a folder only when your code needs it. The layout every Go service shares:

```text
cmd/<service>/                 main.go (wiring) + main_test.go (end-to-end spec)
internal/
  domain/<context>/            business rules: standard library only, no I/O, no struct tags
  app/<usecase>/               use cases; each declares the small interfaces it needs
  infra/<technology>/          adapters: postgres, valkey, kafka feeds, rest, metrics
  integrations/<system>/       clients of systems the service does not own: LLM providers, other services
  platform/                    shared plumbing: config, secrets, logging, health, shutdown
resources/                     configs per profile, contract copies, migrations and SQL
```

| I'm adding... | It goes in |
|---|---|
| A business rule or invariant (budget math, routing choice) | `internal/domain/<context>` |
| A use case that coordinates rules and I/O | `internal/app/<usecase>` |
| Code that talks to this service's database, cache or queue, or serves its HTTP API | `internal/infra/<technology>` |
| Code that calls an LLM provider or another Switchyard service | `internal/integrations/<system>` |
| Config, logging or server plumbing every service needs | `internal/platform` |
| Wiring a service together | `cmd/<service>/main.go` |

Imports point inward only: `cmd → infra / integrations → app → domain`. The domain never imports the outer layers.

Step-by-step recipes for adding an endpoint, a domain concept, a use case, a provider, a config setting or a database table: [docs/adding-code.md](docs/adding-code.md).

## 4. Tests

| Kind | Where | Build tag |
|---|---|---|
| Unit | next to the code, `*_test.go` | none |
| Integration (real PostgreSQL, Kafka, Valkey) | next to the adapter, `*_integration_test.go` | `integration` |
| Service end to end, neighbours faked | `cmd/<service>/main_test.go` + one `<domain>_test.go` per domain or use case | `e2e` |
| The whole system through the edge | this repo, `tests/acceptance/` (YAML, Tavern) | none |

- Name tests for the behaviour: `TestLoadSecret_ErrorsWhenUnset`. Prefer table tests; use fake clocks, not sleeps.
- Use [testify](https://github.com/stretchr/testify): `require` when the test can't continue, `assert` otherwise, `assert.Eventually` to wait for async work (never `time.Sleep`).
- Every test calls `t.Parallel()`. Inject dependencies such as `getenv` instead of using `t.Setenv`, which blocks parallel runs.
- A service's `main.go` has a small `main` that builds the logger, handles signals and calls the exported `Run(ctx, args, getenv, stdout) error`. Only `main` exits.
- Its `main_test.go` (black box, `package main_test`) has a `TestMain` that:
  1. starts the containers the service needs;
  2. runs the real migrations;
  3. starts fakes for third-party APIs and for the other Switchyard services, answering in the contracts' shapes;
  4. starts the service with `Run` and waits for `/health`;
  5. runs the tests, then cleans up.
- Tests use unique ids so parallel runs don't collide. One full-flow test checks the API, the database and the events together.

## 5. Code style

golangci-lint and SonarQube enforce most of this; CI fails when it's broken.

- **Small and flat:** functions up to ~60 lines, cognitive complexity ≤ 15, nesting ≤ 4. Return early instead of `else` chains.
- **Names:** say what a thing is (`listener`, not `ln`); no stutter (`budget.Tracker`, not `budget.BudgetTracker`); no `Get` prefix. Never create `utils`, `common` or `models` packages.
- **Comments:** brief, and about *why*. Every package and exported identifier has a doc comment.
- **Constants:** no magic numbers or strings; limits and config keys are named constants.
- **Interfaces:** small (1–3 methods), declared where they're used; constructors return concrete types.
- **Context:** `ctx context.Context` is the first parameter of anything that does I/O.
- **Errors:** wrap with context (`fmt.Errorf("load team %s: %w", id, err)`), check with `errors.Is`/`errors.As`, handle once, map to HTTP status only at the edge.
- **`//nolint`:** only with a specific linter and a reason.

## 6. Logging and shutdown

- Log with `log/slog` (JSON); the access log already writes one line per request.
- Levels: INFO for lifecycle and access lines, WARN for degraded-but-serving, ERROR when someone must act. DEBUG is off by default.
- **Never log** prompt or completion text, `Authorization` headers, API keys or passwords. Wrap credentials in `platform.Secret`; it prints `[REDACTED]`.
- Services serve HTTP with `platform.ListenAndServe`. On `SIGTERM` it stops accepting requests, and lets in-flight ones finish within the service's drain timeout (`server.drain_timeout`).

## 7. Bugs and security

Open an issue for bugs. Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md), never in a public issue.
