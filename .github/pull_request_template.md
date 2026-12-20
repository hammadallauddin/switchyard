## Summary

<!-- What does this change and why? -->

## Test evidence

<!-- Commands you ran and what they showed. -->

## Checklist

<!-- Lint, coverage and security scans are enforced by CI; these are the things a reviewer checks by hand. -->

- [ ] One feature; branch `<type>/<short-description>`; title follows Conventional Commits
- [ ] `make all` passes locally
- [ ] Unit tests cover the change; an e2e test covers any behaviour a user can see
- [ ] New behaviour has logs (once, at the edge), metrics and, if it can page, an alert with a runbook entry
- [ ] Errors are wrapped and handled once
- [ ] No secrets, API keys or prompt text are logged
- [ ] OpenAPI spec, README and `prr.md` updated where behaviour, endpoints or operations changed
