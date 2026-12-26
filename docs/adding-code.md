# Adding code

Where a change goes, then short recipes for the common changes inside a
service. Each recipe lists the files to touch, in order. Run the repo's
`make all` before you push; it fails if a step is missed.

## Which repo

| The change | Repo |
|---|---|
| Chat API, providers, the model chain, routing, rate limits, budget enforcement, key checks | llm-gateway |
| Teams, their limits and budgets, API keys, the audit log, tenancy events | team-manager |
| Usage events stored, spend reports, keys' last use, retention, month-to-date spend | usage-ledger |
| The operator's web app | admin-console |
| A contract between services, the local stack (Compose, edge, monitoring), acceptance tests, ops scripts | switchyard (this repo) |

A change that touches two services goes in this order, one PR each:

1. **The contract here**, in `contracts/`. Add fields as optional; a breaking
   change is a new version served beside the old one ([contracts/README.md](../contracts/README.md)).
2. **The producer**: its copy in `resources/contracts/` (its
   `make check-contracts` compares it with `main` here), the code, and its tests.
3. **Each consumer**, the same way.
4. **This repo**, if the stack or the acceptance tests need to know.

A new route on a service's public or admin API also needs a `location` in
`deploy/nginx/edge-routes.conf` if its prefix is not routed to that
service yet, and a stage in `tests/acceptance/`.

## Inside a Go service

The three Go services share one layout (llm-gateway, team-manager and
usage-ledger each have it):

```text
cmd/<service>/              main.go (composition root), configuration.go, the e2e spec (*_test.go)
internal/domain/<context>/  business rules: standard library only
internal/app/<usecase>/     use cases; each declares the small interfaces it needs
internal/infra/<technology>/ adapters: rest, postgres, kafka feeds, valkey, metrics
internal/integrations/<x>/  clients of systems the service does not own (providers, neighbours)
internal/platform/          config, secrets, logging, telemetry, servers, Kafka
resources/                  config per profile, contract copies, migrations and queries
```

Imports point inward only: `cmd → infra / integrations → app → domain`.

### An endpoint

1. **DTOs** in `internal/infra/rest/wire.go`: the request and response
   structs with `json` tags, a comment on each field (it becomes the field's
   description in Swagger), and `} // @name PublicName` after the struct.
   Add a `toDomain()`-style method that maps the request to the domain type
   and names the field when something is wrong.
2. **Handler** in the area's controller, `internal/infra/rest/<area>_controller.go`
   (a new area gets a new file with a `<Area>Controller` struct and a
   `New<Area>Controller` constructor). Decode, call the app service,
   write the answer with `writeJSON` or `writeError`. Above it, a short swag
   comment:

   ```go
   // getTeam answers GET /admin/v1/teams/{id}.
   //
   //	@Summary	Get a team
   //	@Tags		teams
   //	@Produce	json
   //	@Param		id	path		string	true	"team ID"
   //	@Success	200	{object}	teamResponse
   //	@Failure	404	{object}	errorBody
   //	@Router		/admin/v1/teams/{id} [get]
   func (c *TeamController) getTeam(w http.ResponseWriter, r *http.Request) {
   ```

3. **Route**: one line in the table in `internal/infra/rest/rest.go`:

   ```go
   {Method: http.MethodGet, Path: "/admin/v1/teams/{id}", Handler: c.Teams.getTeam},
   ```

   A new controller also gets a field in `rest.Controllers` and is built in
   `cmd/<service>/main.go`.
4. **Docs**: `make docs` regenerates `api/openapi/<service>.yaml` and
   `.json`. Never edit those by hand. The spec test fails if a route has no
   swag comment. An admin endpoint the console uses means a new copy of the
   `.json` in admin-console's `resources/api/` (below).
5. **Tests**: a handler test in `<area>_controller_test.go` with a fake of
   the service, an e2e scenario in `cmd/<service>/<domain>_test.go`, and a
   stage in this repo's `tests/acceptance/` for each response a client can
   get through the edge.

### A domain concept

`internal/domain/<context>/<concept>.go`: types, their rules, and errors.

- Standard library only: no I/O, no `context`, no struct tags, no logging.
- A constructor (`NewBudget(...) (Budget, error)`) or a `Validate()` keeps
  invalid values out; errors are package-level `var ErrX = errors.New(...)`.
- Plain table-driven tests, no fakes needed. Aim for 100% coverage.

### A use case (app service)

`internal/app/<usecase>/<usecase>.go`.

- It coordinates domain rules and I/O. It **declares the small interfaces it
  needs** (a repository, a provider, a neighbour's client), next to where it
  uses them.
- Constructor `New(deps..., opts Options) *Service`. Every tunable value goes
  in `Options`, and from there into the config.
- Tests use hand-written fakes of those interfaces.
- Wire it in `cmd/<service>/main.go`, passing in the resources it needs.

### An LLM provider (llm-gateway)

`internal/integrations/<provider>/`: `<provider>.go` (the `provider.Provider`
methods), `wire.go` (its JSON shapes), `stream.go` (its stream format).

1. Map the provider's errors to `*provider.Error` (status, `Retryable`,
   `RetryAfter`), so the router knows whether to retry, fall back or give up.
2. Give the package a `Register(factory)` function and call it where
   `cmd/llm-gateway/main.go` builds the providers.
3. Tests run against `httptest`; add its API to `internal/mock/llm` if the
   e2e spec should cover it.

### A call to another service

`internal/integrations/<service>/`: a client of the other service's
internal API, shaped by the contract in `resources/contracts/http/`.

- It sends the service token (`Authorization: Bearer`), has a timeout, and
  never puts the token in an error.
- The use case that needs it declares the interface; the client satisfies it.
- Decide what happens while the other service is down, and test it in the
  e2e spec with the fake neighbour stopped. The gateway serves its last key
  snapshot while team-manager is down, for example.

### An outside resource (database pool, queue, cache)

`cmd/<service>/main.go` opens every resource, and its e2e spec does the
same. Add a resource in both:

1. **`main.go`**: a field in `resources`, opened from its config block
   (connection settings, pool size), closed in reverse order, and passed to
   the services that need it. If readiness depends on it, give the health
   checks one that pings it.
2. **The e2e spec**: start it as a container (Testcontainers) or an
   in-process fake, and point the test profile at it. Pick the lightest
   faithful image (Kafka: `apache/kafka-native`, ready in about a second).
3. **This repo's `deploy/compose.yaml`**: add it with a health check and the
   same image, so `make up` runs it.

A resource that can fail per request picks a side:

- The rate limiter fails open: a Valkey outage must not stop traffic.
- The budget tracker degrades to a per-replica share.
- The usage publisher drops (and counts) events rather than hold a request.
- usage-ledger's consumer retries a record while its store fails, so a
  database outage delays the ledger but loses nothing.

### A config setting

1. A field in the right block of `cmd/<service>/configuration.go`, with a
   default if it has one and a check in its validation.
2. The same key, with a comment, in every `resources/config/configuration-<profile>.yaml`.
3. A secret is never a value in the file: the file names an environment
   variable (`api_key_env: GEMINI_API_KEY`), read with `platform.LoadSecret`.
   In the stack, give it as a Compose secret through `<NAME>_FILE`.

### A database table, query and repository (team-manager, usage-ledger)

PostgreSQL with goose (migrations) and sqlc (query code). Each service has
its own database; never query another's.

1. **Migration**: `resources/database/migrations/NNNN_<what>.sql`, the next
   number, with `-- +goose Up` and `-- +goose Down` sections. Never edit one
   that is merged; add a new one.
2. **Queries**: plain SQL in `resources/database/queries/<context>.sql`,
   each named for sqlc (`-- name: Team :one`), with explicit column lists and
   an index behind every lookup. `make generate` (sqlc in Docker) writes the
   Go code into `internal/infra/postgres/queries`; never edit it. CI fails if
   it is out of date.
3. **Repository**: `internal/infra/postgres/`. It wraps the generated
   queries, maps rows to domain types, and satisfies the interface the use
   case declared (`var _ admin.TeamRepository = (*Repository)(nil)`).
   Not-found becomes the domain's `ErrNotFound`; a database error never
   leaves the package unwrapped.
4. **Tests**: an integration test (build tag `integration`) against a real
   Postgres from Testcontainers, with the real migrations, plus the e2e
   scenario for the use case.
5. **Naming**: plural snake_case tables, `*_at` timestamps, named
   constraints (`pk_`, `uq_`, `fk_`, `ck_`, `ix_`).

### An event

1. Change the contract here first (above).
2. team-manager's tenancy events are written to its outbox in the same
   transaction as the change and relayed to Kafka, keyed by team.
3. Per-request events (usage) skip the outbox: there is no transaction to
   join. Each carries its own `event_id` (a UUIDv7), which the consumer
   dedupes by; never dedupe by a value the client sends, such as
   `request_id`. They go straight to Kafka, never blocking the request.
4. Each side tests its JSON against its copy of the contract's schema.

### A Kafka consumer

- **Every replica must see every record** (a change signal, as the gateway's
  tenancy feed): a plain consumer from the topic's end.
- **Each record is handled once by the fleet** (usage-ledger): a consumer
  group, starting a new group at the topic's start, committing offsets only
  after handling. Delivery is at least once, so handling must be idempotent;
  a record that can never be handled is logged and skipped, so it never
  blocks its partition.

### A metric

Prometheus stays in `internal/infra/metrics`; nothing else imports its
collectors.

1. Where the event happens, the consumer declares a small observer
   interface for it and takes one, optional (nil tells no one). Or wrap a
   port the component already uses, which needs no change to it.
2. Implement it in `internal/infra/metrics`: name the metric
   `switchyard_<noun>_<unit>` (`_total` for counters, `_seconds` for
   durations), and label it by bounded values only (team slug, route
   pattern, provider name; never an ID or a raw path).
3. State that already exists (breakers, a snapshot's age) is read at
   scrape time with a `GaugeFunc`, not kept in a second copy.
4. Test it with `prometheus/client_golang/prometheus/testutil`. Then, in
   this repo, add a panel to a dashboard in `deploy/grafana/dashboards/`,
   and an alert with a runbook in the README if someone must act on it.

### A span

Tracers and propagators are injected; there is no global OpenTelemetry
state, and a nil tracer traces nothing. A span is named for its operation,
not its data (`chat <model>`, `process <topic>`), uses semantic-convention
attributes where they exist, and never holds prompt, completion, key or
error text. Work that crosses Kafka carries the trace context in the
record's headers. Test spans with `sdk/trace/tracetest.NewSpanRecorder`.

## A console page (admin-console)

1. Copy the service's new `api/openapi/<service>.json` into
   `resources/api/`, then `make gen-api`: `src/api/<service>-schema.d.ts`
   gets the new types (`make check` fails if they are stale, and
   `make check-contracts` if the copy differs from the service's `main`).
2. Add the call to `createClient` in `src/api/client.ts` (and to
   `fakeClient` in `src/test/render.tsx`), with a test in `client.test.ts`.
3. A page is a folder under `src/` (`teams/`, `reports/`) reading through
   `useClient()` with TanStack Query; query keys start with the resource
   (`['teams', id, 'keys']`) so a change can refresh what it touched.
   Add it to `src/routes.tsx` and the navigation in `layout/AppShell.tsx`.
4. Test it the way a person uses it (`renderAt('/path', client)`, then
   Testing Library roles and labels). A flow worth seeing in a browser gets
   a Playwright test in `e2e/`, with the endpoint added to `e2e/fake-api.ts`.

Amounts are micro-dollars in the API and dollars on screen
(`format/money.ts`); dates are UTC (`format/date.ts`). Secrets the API
returns once (a new key) live in component state only, never in the query
cache.

## A new service in the stack

1. Its own repo, with the same layout, Makefile targets, CI jobs and
   ruleset as the others, and a `local` profile for this stack.
2. In this repo: a service in `deploy/compose.yaml` (built from
   `${SWITCHYARD_REPOS:-../..}/<repo>`, read-only, capabilities dropped, a
   memory limit), its secrets in `make secrets`, its database in
   `deploy/postgres/create-service-databases.sh` if it has one, its routes
   in `deploy/nginx/`, a scrape job in `deploy/prometheus/prometheus.yml`,
   its repo in the Makefile's `SERVICE_REPOS` and a checkout step in the
   `e2e-tests` job.

## Naming

- **Repos and services** say what they own (`usage-ledger`, not
  `service-b`); the Compose service, the image, the Prometheus job and the
  `service.name` in traces and logs all use the repo's name.
- **Files** are named after what they hold: `chat_controller.go`, `router.go`.
  A test file is named after the file it tests: `router.go` →
  `router_test.go`.
- **E2e tests** (`cmd/<service>`) are organised by domain or use case:
  `chat_test.go` covers the chat domain, `budget_test.go` budgets, and
  `main_test.go` mirrors `main.go` (harness and startup). Each scenario
  asserts the whole effect: the API answer, the database change and the
  published event.
- **Tests** are `Test<Type>_<Behaviour>` for the type or function under test:
  `TestChatController_BodyTooLarge`, `TestBreaker_OpensAfterNFailures`. E2e
  tests are `TestE2E_<Behaviour>`; an e2e test that proves a feature or
  failure mode the README lists is `TestScenario_<id>_<Behaviour>`
  (`TestScenario_S4_KeyRevokedAcrossReplicas`), in its domain's file.
- **Folders** are packages: short, lowercase, one word, no stutter
  (`routing.Router`, not `routing.RoutingService`).
