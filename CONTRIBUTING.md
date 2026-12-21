# Contributing to Switchyard

## 1. Set up

You need Go 1.27, Git, `make` (Windows: `winget install ezwinports.make`, or WSL), [golangci-lint](https://golangci-lint.run/welcome/install/) v2, and Docker for integration and e2e tests. Scripts are POSIX shell; on Windows use Git Bash or WSL.

```sh
git clone git@github.com:hammadallauddin/switchyard.git
cd switchyard
make all        # the checks CI runs that need no Docker: clean, tidy, lint, test, cover (80%), build
```

`make help` lists every target.

## 2. Make a change

1. Branch from `main`: `<type>/<short-description>`, type `feat`, `fix`, `chore`, `docs` or `test` (e.g. `feat/gemini-streaming`). One feature per branch.
2. Write the code and its tests (see sections 3 and 4).
3. Run `make all` (it fails if coverage is under 80%). If you touched storage, messaging or service wiring, also run `make test-integration test-e2e` (needs Docker).
4. Commit with [Conventional Commits](https://www.conventionalcommits.org/): `feat(gateway): stream responses`, `fix(budget): ...`.
5. Open a pull request and fill in the checklist. It merges after **one approval** and these checks pass:

| Check | What it does |
|---|---|
| `lint` | golangci-lint: every linter (go vet included) and the formatting check |
| `unit-tests`, `e2e-tests` | tests with the race detector; e2e with Testcontainers |
| `quality-gate` | SonarQube: coverage ≥ 80%, no new bugs or vulnerabilities |
| `image-scan` | builds images, Trivy scan |
| `secret-scan`, `vulnerability-scan` | leaked secrets (gitleaks), vulnerable dependencies (govulncheck) |
| `code-security-scan` | security bugs in our code (CodeQL) |

Nobody pushes to `main` directly; only the owner can bypass the rules. Fork PRs get no secrets, so the owner re-runs `quality-gate` from a branch.

These rules are the ruleset in `.github/rulesets/protect-main.json`. If you rename a required job, update that file in the same PR; after it merges, the owner applies it:

```sh
gh api -X PUT "repos/{owner}/{repo}/rulesets/$(gh api 'repos/{owner}/{repo}/rulesets' --jq '.[] | select(.name == "protect-main") | .id')" --input .github/rulesets/protect-main.json
```

On a new repository, create it once with `gh api -X POST 'repos/{owner}/{repo}/rulesets' --input .github/rulesets/protect-main.json`.

## 3. Where code goes

Create a folder only when your code needs it. The target layout:

```text
cmd/<service>/                 main.go (wiring) + main_test.go (end-to-end spec)
internal/
  domain/<context>/            business rules: standard library only, no I/O, no struct tags
  app/<usecase>/               use cases; each declares the small interfaces it needs
  infra/<technology>/          adapters: postgres, redis, nats, rest
  integrations/<provider>/     one adapter per external LLM provider
  platform/                    shared plumbing: config, secrets, logging, health, shutdown
resources/                     configs per profile, migrations and SQL per database, event schemas
tests/                         system e2e scenarios, benchmarks, load tests
```

| I'm adding... | It goes in |
|---|---|
| A business rule or invariant (budget math, routing choice) | `internal/domain/<context>` |
| A use case that coordinates rules and I/O | `internal/app/<usecase>` |
| Code that talks to a database, cache, queue or HTTP API we own | `internal/infra/<technology>` |
| Code that talks to an LLM provider | `internal/integrations/<provider>` |
| Config, logging or server plumbing every service needs | `internal/platform` |
| Wiring a service together | `cmd/<service>/main.go` |

Imports point inward only: `cmd → infra / integrations → app → domain`. The domain never imports the outer layers.

Step-by-step recipes for adding an endpoint, a domain concept, a use case, a provider, a config setting or a database table: [docs/adding-code.md](docs/adding-code.md).

## 4. Tests

| Kind | Where | Build tag |
|---|---|---|
| Unit | next to the code, `*_test.go` | none |
| Integration (real Postgres, Redis, NATS) | next to the adapter, `*_integration_test.go` | `integration` |
| Service end to end | `cmd/<service>/main_test.go` + one `<feature>_test.go` per feature | `e2e` |
| System scenarios | `tests/e2e/` | `e2e` |

- Name tests for the behaviour: `TestLoadSecret_ErrorsWhenUnset`. Prefer table tests; use fake clocks, not sleeps.
- Use [testify](https://github.com/stretchr/testify): `require` when the test can't continue, `assert` otherwise, `assert.Eventually` to wait for async work (never `time.Sleep`).
- Every test calls `t.Parallel()`. Inject dependencies such as `getenv` instead of using `t.Setenv`, which blocks parallel runs.
- A service's `main.go` has a small `main` that builds the logger, handles signals and calls the exported `Run(ctx, args, getenv, stdout) error`. Only `main` exits.
- Its `main_test.go` (black box, `package main_test`) has a `TestMain` that:
  1. starts the containers the service needs;
  2. runs the real migrations;
  3. starts fakes for third-party APIs;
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
