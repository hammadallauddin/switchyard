# Production Readiness Review (PRR)

**Owner:** [@hammadallauddin](https://github.com/hammadallauddin) · **Last updated:** 2026-12-21

A living document: update it in the same pull request as any change to architecture, dependencies, observability, security or operations. Link to code instead of copying it. Rows are added as features land; an outdated PRR is a bug.

| Area | Item | Where |
|---|---|---|
| Observability | Structured JSON logs; secrets and credentials redacted | `internal/platform/logger.go`, `accesslog.go` |
| Reliability | Graceful shutdown: drain, cancel long requests, close dependencies in reverse order | `internal/platform/server.go`, `lifecycle.go` |
| Reliability | Liveness and readiness endpoints | `internal/platform/health.go` |
| Security | Secrets never in git or logs; gitleaks in CI | `internal/platform/secret.go`, `.github/workflows/quality-checks.yml` |
| Security | Supply chain: SHA-pinned actions, Dependabot (Go, Actions, Docker base images), govulncheck, CodeQL | `.github/` |
| Security | Images: distroless, non-root (UID 1000), run with a read-only filesystem and no capabilities; private docs excluded from the build context | `Dockerfile`, `.dockerignore` |
| Security | Provider API keys held as `platform.Secret`, so logged configs never show them | `internal/app/provider/factory.go` |
| Reliability | Every provider failure is classified retryable or not, with the provider's requested wait | `internal/app/provider/provider.go`, `internal/integrations/` |
| Reliability | Failures can be injected on demand (status, delay, cut stream) to prove failover | `internal/mockllm/faults.go` |
| Reliability | Streams: a cut or truncated stream is a retryable error chunk, never a silent short answer; cancelling the client stops the upstream call; the timeout bounds time to first byte only | `internal/app/provider/stream.go` |
| Reliability | SSE lines capped at 1 MiB, so a broken upstream cannot exhaust memory | `internal/infra/sse/reader.go` |
| Observability | Each service logs the config file it loaded at startup | `cmd/mockllm/main.go` |
| Operations | Required checks on `main`: lint, unit-tests, e2e-tests, quality-gate (≥ 80%), image-scan, secret-scan, vulnerability-scan, code-security-scan | `.github/rulesets/protect-main.json` |

## Review history

| Date | Reviewer | Outcome |
|---|---|---|
| 2026-12-20 | @hammadallauddin | v0.1, foundation |
| 2026-12-21 | @hammadallauddin | v0.2, provider layer and mockllm |
| 2026-12-21 | @hammadallauddin | v0.3, streaming and the Anthropic adapter (pending review) |
