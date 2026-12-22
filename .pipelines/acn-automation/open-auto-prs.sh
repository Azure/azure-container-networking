#!/usr/bin/env bash
# Opens PRs as acn-automation[bot] for auto/* branches pushed by GitHub Actions.
# Branch naming: auto/backport/<id>/release/<x> targets release/<x> (<id> is a PR number or a single segment such as go-bump-1.26.12-<digest>); any other auto/* targets master.
# SOURCE_BRANCH=refs/heads/auto/... handles only that branch (push-triggered run); otherwise all
# auto/* branches are swept. MODE=canary only mints, reads the repo and revokes. DRY_RUN=true lists
# what would be opened.
set -euo pipefail

: "${REPO:?owner/name}" "${MODE:=open-prs}" "${DRY_RUN:=false}" "${MAX_AGE_DAYS:=7}" "${RUN_URL:=}" "${SOURCE_BRANCH:=}"
SOURCE_BRANCH=${SOURCE_BRANCH// /}
if [ -n "$SOURCE_BRANCH" ] && ! [[ $SOURCE_BRANCH =~ ^refs/heads/auto/[A-Za-z0-9._/-]+$ ]]; then
  echo "SOURCE_BRANCH must be refs/heads/auto/<name>, got '$SOURCE_BRANCH'" >&2
  exit 1
fi
script_dir=$(cd "$(dirname "$0")" && pwd)

if [ "$MODE" = canary ]; then
  PERMISSIONS_JSON='{"contents":"read"}'
else
  PERMISSIONS_JSON='{"contents":"read","pull_requests":"write"}'
fi
token=$(PERMISSIONS_JSON="$PERMISSIONS_JSON" "$script_dir/../../.github/scripts/mint-app-token.sh")
echo "##vso[task.setsecret]$token"
revoke() {
  local rc=$?
  if curl -fsS -o /dev/null -X DELETE -H "Authorization: Bearer $token" https://api.github.com/installation/token; then
    echo "token revoked" >&2
  else
    echo "token revocation failed" >&2
    [ "$rc" -ne 0 ] || rc=1
  fi
  exit "$rc"
}
trap revoke EXIT

gh_api() { curl -fsS -H "Authorization: Bearer $token" -H "Accept: application/vnd.github+json" \
  -H "X-GitHub-Api-Version: 2022-11-28" "$@"; }

if [ "$MODE" = canary ]; then
  gh_api "https://api.github.com/repos/$REPO" | jq -r '"read ok: \(.full_name) default=\(.default_branch)"'
  exit 0
fi

cutoff=$(date -u -d "-$MAX_AGE_DAYS days" +%s)
owner=${REPO%%/*}
if [ -n "$SOURCE_BRANCH" ]; then
  refs=$SOURCE_BRANCH
else
  # Standalone assignment so request/parse failures abort the run under set -e.
  refs=$(gh_api "https://api.github.com/repos/$REPO/git/matching-refs/heads/auto/" | jq -r '.[].ref')
fi
for ref in $refs; do
  branch=${ref#refs/heads/}
  commit=$(gh_api "https://api.github.com/repos/$REPO/commits/$branch")
  committer=$(jq -r '.committer.login // ""' <<<"$commit")
  date=$(date -u -d "$(jq -r .commit.committer.date <<<"$commit")" +%s)
  if [ "$committer" != "github-actions[bot]" ]; then echo "skip $branch: last commit by '$committer'"; continue; fi
  if [ "$date" -lt "$cutoff" ]; then echo "skip $branch: older than $MAX_AGE_DAYS days"; continue; fi
  pr_count=$(gh_api "https://api.github.com/repos/$REPO/pulls?state=all&head=$owner:$branch" | jq -e length)
  if [ "$pr_count" -gt 0 ]; then
    echo "skip $branch: a PR already exists or existed"
    continue
  fi

  base=master
  if [[ $branch =~ ^auto/backport/[^/]+/(release/.+)$ ]]; then base=${BASH_REMATCH[1]}; fi
  title=$(jq -r '.commit.message | split("\n")[0]' <<<"$commit")
  body=$(jq -r '.commit.message | split("\n")[1:] | join("\n")' <<<"$commit")
  body+=$'\n\n---\n'"Opened automatically by acn-automation from branch \`$branch\`."
  [ -n "$RUN_URL" ] && body+=" [ADO run]($RUN_URL)"

  # ADO renders boolean parameters as True/False.
  if [ "${DRY_RUN,,}" = true ]; then
    echo "dry-run: would open PR $branch -> $base: $title"
    continue
  fi
  jq -nc --arg t "$title" --arg h "$branch" --arg b "$base" --arg body "$body" \
    '{title:$t,head:$h,base:$b,body:$body,draft:false}' |
    gh_api -X POST "https://api.github.com/repos/$REPO/pulls" -d @- | jq -r '"opened #\(.number) \(.html_url)"'
done
