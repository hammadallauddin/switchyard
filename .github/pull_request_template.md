## Summary

<!-- What does this change and why? -->

Closes #

## Test evidence

<!-- Commands you ran and what they showed. -->

## Checklist

- [ ] One feature in this PR; branch named `<type>/<short-description>`
- [ ] `make vet lint test` (or `make all`) passes locally
- [ ] Unit tests added or updated; e2e scenario added or updated for any behaviour a user can see
- [ ] Logs: new paths log once at the edge, with the standard fields
- [ ] Metrics: new behaviour has a metric (and a dashboard panel if it matters)
- [ ] Alerts: anything that can page has an alert rule and a runbook entry
- [ ] `prr.md` updated if readiness, dependencies or operations changed
- [ ] Coverage is not lower than before
- [ ] No new `//nolint` without a specific linter and a reason
- [ ] Every exported identifier has a doc comment
- [ ] No magic numbers or strings
- [ ] Errors are wrapped and handled once
- [ ] No secrets, API keys or prompt text are logged
- [ ] OpenAPI spec updated for any endpoint change
- [ ] README updated if behaviour, setup or configuration changed
- [ ] Pull request title follows Conventional Commits
