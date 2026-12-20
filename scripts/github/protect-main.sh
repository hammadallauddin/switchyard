#!/bin/sh
# Applies protect-main.json to the default branch: pull request with 1
# approval, all required checks passing, no force pushes or deletion; only the
# Repository admin role (the owner, on a personal repo) may bypass.
# Run as the owner, with the GitHub CLI signed in, whenever the JSON changes
# (for example after renaming a required CI job). Usage: protect-main.sh [owner/repo]
set -eu
repo="${1:-$(gh repo view --json nameWithOwner --jq .nameWithOwner)}"
cd "$(dirname "$0")"
existing="$(gh api "repos/$repo/rulesets" --jq '.[] | select(.name == "protect-main") | .id')"
if [ -n "$existing" ]; then
  gh api -X PUT "repos/$repo/rulesets/$existing" --input protect-main.json >/dev/null
  echo "updated ruleset protect-main ($existing) on $repo"
else
  gh api -X POST "repos/$repo/rulesets" --input protect-main.json >/dev/null
  echo "created ruleset protect-main on $repo"
fi
