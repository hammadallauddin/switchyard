# Contracts

How the Switchyard services talk to each other. These files are the
canonical copies: every service repo carries a copy of the ones it produces
or consumes under `resources/contracts/`, and its CI fails when that copy
differs from the file here on `main`.

| File | Producer | Consumers |
|---|---|---|
| `events/tenancy-event.v1.json` | team-manager (topic `switchyard.tenancy.v1`) | llm-gateway |
| `events/usage-event.v1.json` | llm-gateway (topic `switchyard.usage.v1`) | usage-ledger |
| `http/team-manager-internal.v1.yaml` | team-manager | llm-gateway |
| `http/usage-ledger-internal.v1.yaml` | usage-ledger | llm-gateway |

## Changing a contract

1. Add fields as optional; never remove or change one. A breaking change
   needs a new version (`v2` topic or path) served beside the old one.
2. Change the file here first, in its own PR.
3. Then update the copy in each producer and consumer repo, each in its own
   PR, with tests for the new field.

Internal HTTP APIs need the shared service token
(`Authorization: Bearer <token>`); the edge answers 404 for `/internal/`.
