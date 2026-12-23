# Adding code

Short recipes for the common changes. Each lists the files to touch, in order.
Run `make all` before you push; it fails if a step is missed.

Imports point inward only: `cmd → infra / integrations → app → domain`.

## An endpoint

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
   // getTeam answers GET /v1/teams/{id}.
   //
   //	@Summary	Get a team
   //	@Tags		teams
   //	@Produce	json
   //	@Param		id	path		string	true	"team ID"
   //	@Success	200	{object}	teamResponse
   //	@Failure	404	{object}	errorBody
   //	@Router		/v1/teams/{id} [get]
   func (c *TeamController) getTeam(w http.ResponseWriter, r *http.Request) {
   ```

3. **Route**: one line in the table in `internal/infra/rest/rest.go`:

   ```go
   {Method: http.MethodGet, Path: "/v1/teams/{id}", Handler: c.Teams.getTeam},
   ```

   A new controller also gets a field in `rest.Controllers` and is built in
   `services.controllers` in `cmd/service/main.go`.
4. **Docs**: `make docs` regenerates `api/openapi/switchyard.yaml` and
   `.json`. Never edit those by hand. The spec test fails if a route has no
   swag comment.
5. **Tests**: a handler test in `<area>_controller_test.go` with a fake of
   the service, and a stage in `tests/acceptance` for each response code the
   swag comment documents (`make acceptance-coverage` fails otherwise). A
   code no running service can be made to give goes in `notInAcceptance`
   in `internal/infra/rest/acceptance_test.go`, with the reason.

## A domain concept

`internal/domain/<context>/<concept>.go`: types, their rules, and errors.

- Standard library only: no I/O, no `context`, no struct tags, no logging.
- A constructor (`NewBudget(...) (Budget, error)`) or a `Validate()` keeps
  invalid values out; errors are package-level `var ErrX = errors.New(...)`.
- Plain table-driven tests, no fakes needed. Aim for 100% coverage.

## A use case (app service)

`internal/app/<usecase>/<usecase>.go`.

- It coordinates domain rules and I/O. It **declares the small interfaces it
  needs** (a repository, a provider), next to where it uses them.
- Constructor `New(deps..., opts Options) *Service` (like `routing.New`). Every tunable value goes
  in `Options`, and from there into the config.
- Tests use hand-written fakes of those interfaces.
- Wire it in `newServices` in `cmd/service/main.go`, passing in the
  resources it needs (see "An outside resource" below).

## An LLM provider

`internal/integrations/<provider>/`: `<provider>.go` (the `provider.Provider`
methods), `wire.go` (its JSON shapes), `stream.go` (its stream format).

1. Map the provider's errors to `*provider.Error` (status, `Retryable`,
   `RetryAfter`), so the router knows whether to retry, fall back or give up.
2. Give the package a `Register(factory)` function and call it in
   `openProviders` in `cmd/service/main.go`.
3. Tests run against `httptest`; add its API to `internal/mock/llm` if the
   e2e spec should cover it.

## An outside resource (database pool, queue, bucket)

`cmd/service/main.go` opens every resource, and `main_test.go` does the
same for the e2e tests. Add a resource in both:

1. **`main.go`**: a field in `resources`, opened in `openResources` from its
   config block (connection settings, pool size), closed in
   `resources.close` (in reverse order), and passed to the services that
   need it in `newServices`. If readiness depends on it, give
   `platform.NewHealth` a check that pings it.
2. **`main_test.go`**: start it in `runE2E` step 1, as a container
   (Testcontainers, in `startContainers`) or an in-process fake (a
   `start<Name>` helper in `main_test.go`), and point the test profile at
   it. Pick the lightest faithful image (Kafka: `apache/kafka-native`,
   ready in about a second).
3. **`deploy/compose.yaml`**: add the service with a health check and the
   same image, so `make up` runs it locally.

The control plane is the worked example: `openControlPlane` opens the pool
(migrating it when `database.migrate` is set, under an advisory lock so
replicas can start together), Kafka (`openKafka`: the producer, the topics,
the change feed and the ledger's group consumer) and Valkey; `newServices`
builds the admin service, auth, the key syncer, the rate limiter, the
budget tracker, the usage publisher, the ledger, its consumer and its
retention job; the background work (relay, change feed, syncer, usage
consumer, retention) runs beside the server (`startBackground`) and stops
after requests drain, after the usage events are flushed.

A resource that can fail per request picks a side: the rate limiter fails
open (a Valkey outage must not stop traffic), the budget tracker degrades
to a per-replica share, and the usage publisher drops (and counts) events
rather than hold a request. The ledger's consumer retries a record while
the store fails, so a database outage delays the ledger but loses nothing.

A background job that must run on one replica at a time (retention) takes
a PostgreSQL advisory lock with `pg_try_advisory_lock` on one connection,
skips the round when another replica holds it, and releases it on a fresh
context.

## A config setting

1. A field in the right block of `cmd/service/config.go`, with a default if
   it has one and a check in `validate()`.
2. The same key, with a comment, in every `resources/config/configuration-<profile>.yaml`.
3. A secret is never a value in the file: the file names an environment
   variable (`api_key_env: GEMINI_API_KEY`), read with `platform.LoadSecret`.

## A database table, query and repository

PostgreSQL with goose (migrations) and sqlc (query code):

1. **Migration**: `resources/database/migrations/NNNN_<what>.sql`, the next
   number, with `-- +goose Up` and `-- +goose Down` sections. Never edit one
   that is merged; add a new one. At startup (`database.migrate: true`) goose
   applies only migrations not yet recorded in the `migrations` table.
2. **Queries**: plain SQL in `resources/database/queries/<context>.sql`,
   each named for sqlc (`-- name: Team :one`), with explicit column lists and
   an index behind every lookup. `make generate` (sqlc in Docker) writes the
   Go code into `internal/infra/postgres/queries`; never edit it. CI fails if
   it is out of date.
3. **Repository**: `internal/infra/postgres/`. It wraps the generated
   queries, maps rows to domain types, saves an aggregate with its outbox
   and audit rows in one transaction, and satisfies the interface the use
   case declared:

   ```go
   var _ admin.TeamRepository = (*Repository)(nil)
   ```

   Not-found becomes the domain's `ErrNotFound`; a database error never
   leaves the package unwrapped.
4. **Tests**: an integration test (build tag `integration`) against a real
   Postgres from Testcontainers, with the real migrations (each test clones a
   migrated template database), plus the e2e scenario for the use case.
5. **Naming**: plural snake_case tables, `*_at` timestamps, named
   constraints (`pk_`, `uq_`, `fk_`, `ck_`, `ix_`).

## A domain event

1. A type in the domain package's `events.go`, recorded by the aggregate
   method that causes it.
2. Its JSON in `encodeEvent` (`internal/infra/postgres/outbox.go`) and in
   `resources/schemas/tenancy-event.v1.json`; the integration test checks
   one against the other.
3. The outbox relay publishes it to Kafka, keyed by team; assert it in the
   e2e scenario.

Per-request events (usage) skip the outbox: there is no transaction to
join. Each carries its own `event_id` (a UUIDv7), which the consumer
dedupes by; never dedupe by a value the client sends, such as
`request_id`. They go straight to Kafka from a publisher in
`internal/infra/<name>feed`, never blocking the request, with their schema
in `resources/schemas/` checked by a unit test.

## A Kafka consumer

- **Every replica must see every record** (a change signal): a plain
  consumer from the topic's end (`platform.NewKafkaConsumer`).
- **Each record is handled once by the fleet** (the ledger): a consumer
  group (`platform.NewKafkaGroupConsumer`), starting a new group at the
  topic's start, committing offsets only after handling. Delivery is at
  least once, so handling must be idempotent; a record that can never be
  handled is logged and skipped, so it never blocks its partition.

## A metric

Prometheus stays in `internal/infra/metrics`; nothing else imports its
collectors.

1. Where the event happens, the consumer declares a small observer
   interface for it (`completion.Observer`, `rest.GatewayObserver`) and
   takes one, optional (nil tells no one). Alternatively, wrap a port the
   component already uses (`metrics.ControlPlane` wraps the ledger store
   and the outbox producer), which needs no change to the component.
2. Implement it in `internal/infra/metrics`: name the metric
   `switchyard_<noun>_<unit>` (`_total` for counters, `_seconds` for
   durations), label it by bounded values only (team slug, route pattern,
   provider name, never an ID or a raw path), and record durations with
   `observe`, which attaches the trace ID as an exemplar.
3. State that already exists (breakers, a snapshot's age) is read at
   scrape time with a `GaugeFunc` in `RegisterGatewayState`, not kept in a
   second copy.
4. Wire it in `cmd/service/main.go`; test it with
   `prometheus/client_golang/prometheus/testutil`; add a panel to a
   dashboard in `deploy/grafana/dashboards/`, and an alert with a runbook if
   someone must act on it.

## A span

Tracers and propagators are injected (`rest.Tracing`, `routing.Options`,
`usagefeed.ConsumerOptions`); there is no global OpenTelemetry state, and a
nil tracer traces nothing. A span is named for its operation, not its
data (`chat <model>`, `process <topic>`), uses semantic-convention
attributes where they exist, and never holds prompt, completion, key or
error text. Work that crosses Kafka carries the trace context in the
record's headers (`usagefeed.headers`). Test spans with
`sdk/trace/tracetest.NewSpanRecorder`.

## A console page

The console is `web/console` (React, TypeScript). For a new admin endpoint:

1. `make docs`, then `npm run gen:api` in `web/console`: `src/api/schema.d.ts`
   gets the new types (CI fails if it is stale).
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

## Naming

- **Files** are named after what they hold: `chat_controller.go`, `router.go`.
  A test file is named after the file it tests: `router.go` →
  `router_test.go`.
- **E2e tests** (`cmd/service`) are organised by domain or use case, the way
  the service is designed: `chat_test.go` covers the chat domain,
  `policy_test.go` the model chain, and `main_test.go` mirrors `main.go`
  (harness and startup). A new domain or use case gets its own
  `<domain>_test.go`. Once domains raise events, each scenario asserts the
  whole effect: the API answer, the database change and the published
  event.
- **Tests** are `Test<Type>_<Behaviour>` for the type or function under test:
  `TestChatController_BodyTooLarge`, `TestBreaker_OpensAfterNFailures`. E2e
  tests are `TestE2E_<Behaviour>`; an e2e test that proves a feature or
  failure mode the README lists is `TestScenario_<id>_<Behaviour>`
  (`TestScenario_S4_KeyRevokedAcrossReplicas`), in its domain's file.
- **Folders** are packages: short, lowercase, one word, no stutter
  (`routing.Router`, not `routing.RoutingService`).
