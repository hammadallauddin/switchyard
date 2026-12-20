#!/bin/sh
# Applies the main-branch ruleset: pull request with 1 approval, all required
# checks passing, no force pushes or deletion. Only the Repository admin role
# (on a personal repository, the owner alone) may bypass. Run once, as the
# owner, with the GitHub CLI signed in.
set -eu
repo="${1:-hammadallauddin/switchyard}"
cd "$(dirname "$0")"
existing="$(gh api "repos/$repo/rulesets" --jq '.[] | select(.name == "protect-main") | .id')"
if [ -n "$existing" ]; then
  gh api -X PUT "repos/$repo/rulesets/$existing" --input ruleset-main.json >/dev/null
  echo "updated ruleset protect-main ($existing) on $repo"
else
  gh api -X POST "repos/$repo/rulesets" --input ruleset-main.json >/dev/null
  echo "created ruleset protect-main on $repo"
fi
