#!/usr/bin/env bash
# Usage: pr_activity.sh owner/repo [owner/repo...]
# Prints {"since": date, "opened": [...], "merged": [...]} for PRs since $SINCE (default today).
set -euo pipefail
since="${SINCE:-$(date +%F)}"
repo_args=()
for r in "$@"; do repo_args+=(--repo "$r"); done
fields=number,title,url,author,repository,createdAt,closedAt,state
opened=$(gh search prs "${repo_args[@]}" --created ">=$since" --json "$fields" --limit 100)
merged=$(gh search prs "${repo_args[@]}" --merged-at ">=$since" --json "$fields" --limit 100)
printf '{"since":"%s","opened":%s,"merged":%s}\n' "$since" "$opened" "$merged"
