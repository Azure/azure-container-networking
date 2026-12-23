#!/usr/bin/env bash
# Assigns Copilot cloud agent to issues queued by automation.
#
# GitHub only lets user tokens assign Copilot; installation tokens such as acn-automation's normal
# token are rejected. So this uses an acn-automation *user* token (the App acting as the user who
# authorized it once with authorize-app-user.sh), refreshed and rotated by app-user-token.sh. Only
# this pipeline's master run can read it, which the service connection's branch check enforces.
#
# Queue contract: an open issue labeled $QUEUE_LABEL whose author is in $ALLOWED_AUTHORS. Copilot
# branches from the base named in an optional body marker `<!-- copilot-base: release/vX.Y -->`
# (default master). On success the label is removed, so each issue is assigned once.
#
# The issue title/body become Copilot's prompt and Copilot works as the authorizing maintainer, so
# an issue is only accepted if its title and body were never edited, every $QUEUE_LABEL label event
# came from the author, and the base is master or release/vX.Y.
set -euo pipefail

: "${REPO:?owner/name}" "${KV_NAME:?}" "${APP_CLIENT_ID:?}" "${DRY_RUN:=false}"
: "${KV_REFRESH_SECRET:=acn-automation-user-refresh-token}" "${QUEUE_LABEL:=copilot-assign}"
: "${ALLOWED_AUTHORS:=github-actions[bot] acn-automation[bot]}"
export KV_NAME APP_CLIENT_ID KV_REFRESH_SECRET
script_dir=$(cd "$(dirname "$0")" && pwd)

# Until the one-time authorization is done, warn instead of failing the PR-opener run.
if ! az keyvault secret show --vault-name "$KV_NAME" --name "$KV_REFRESH_SECRET" --query id -o tsv >/dev/null 2>&1; then
  echo "##vso[task.logissue type=warning]Key Vault secret '$KV_REFRESH_SECRET' is missing or unreadable; run authorize-app-user.sh. Skipping Copilot assignment."
  exit 0
fi
token=$("$script_dir/app-user-token.sh")
echo "##vso[task.setsecret]$token"

gh_api() { curl -fsS -H "Authorization: Bearer $token" -H "Accept: application/vnd.github+json" \
  -H "X-GitHub-Api-Version: 2022-11-28" "$@"; }

user=$(gh_api https://api.github.com/user | jq -r .login)
echo "assigning as $user"

# Prints every item of a paged list endpoint ($1 already has a query string), or fails if a page
# can't be read or there are more than 50 pages, so callers never act on a partial list.
gh_api_all() {
  local pages='' batch page
  for page in $(seq 1 50); do
    batch=$(gh_api "$1&per_page=100&page=$page") || return 1
    pages+="$batch"$'\n'
    if [ "$(jq length <<<"$batch")" -lt 100 ]; then jq -cs 'add // []' <<<"$pages"; return 0; fi
  done
  return 1
}

# Read every page before filtering, so skipped entries can never hide eligible issues.
issues=$(gh_api_all "https://api.github.com/repos/$REPO/issues?state=open&labels=$QUEUE_LABEL")
count=$(jq 'map(select(.pull_request == null)) | length' <<<"$issues")
echo "$count issue(s) labeled $QUEUE_LABEL"

failed=0
while IFS= read -r issue; do
  [ -n "$issue" ] || continue
  n=$(jq -r .number <<<"$issue")
  author=$(jq -r .user.login <<<"$issue")
  if ! [[ " $ALLOWED_AUTHORS " == *" $author "* ]]; then
    echo "skip #$n: author '$author' is not an automation account"
    continue
  fi
  if ! events=$(gh_api_all "https://api.github.com/repos/$REPO/issues/$n/events?"); then
    echo "##vso[task.logissue type=warning]skip #$n: could not read its full event history"
    continue
  fi
  if jq -e --arg l "$QUEUE_LABEL" --arg a "$author" \
      'any(.[]; (.event == "renamed") or (.event == "labeled" and .label.name == $l and .actor.login != $a))' \
      <<<"$events" >/dev/null; then
    echo "##vso[task.logissue type=warning]skip #$n: renamed or $QUEUE_LABEL applied by someone other than $author"
    continue
  fi
  edited=$(gh_api -X POST https://api.github.com/graphql -d "$(jq -nc --arg o "${REPO%/*}" --arg r "${REPO#*/}" --argjson n "$n" \
    '{query:"query($o:String!,$r:String!,$n:Int!){repository(owner:$o,name:$r){issue(number:$n){lastEditedAt}}}",variables:{o:$o,r:$r,n:$n}}')" \
    | jq -r 'if .data.repository.issue then (.data.repository.issue.lastEditedAt // "") else "lookup failed" end')
  if [ -n "$edited" ]; then
    echo "##vso[task.logissue type=warning]skip #$n: body was edited after creation ($edited)"
    continue
  fi
  if jq -e '.assignees | map(.login) | index("Copilot") or index("copilot-swe-agent[bot]")' <<<"$issue" >/dev/null; then
    echo "#$n already assigned to Copilot"
  else
    base=$(jq -r '.body // ""' <<<"$issue" | grep -oP '<!--\s*copilot-base:\s*\K[A-Za-z0-9._/-]+' | head -1 || true)
    base=${base:-master}
    if ! [[ "$base" =~ ^(master|release/v[0-9]+\.[0-9]+)$ ]]; then
      echo "##vso[task.logissue type=warning]skip #$n: base '$base' is not master or release/vX.Y"
      continue
    fi
    if [ "${DRY_RUN,,}" = true ]; then
      echo "dry-run: would assign Copilot to #$n (base $base)"
      continue
    fi
    req=$(jq -nc --arg r "$REPO" --arg b "$base" \
      '{assignees:["copilot-swe-agent[bot]"],agent_assignment:{target_repo:$r,base_branch:$b}}')
    if ! resp=$(gh_api -X POST "https://api.github.com/repos/$REPO/issues/$n/assignees" -d "$req"); then
      echo "##vso[task.logissue type=error]#$n: assignment request failed (a 403 usually means the App lacks Actions read/write)"
      failed=1
      continue
    fi
    if ! jq -e '.assignees | map(.login | ascii_downcase) | any(startswith("copilot"))' <<<"$resp" >/dev/null; then
      echo "##vso[task.logissue type=error]#$n: Copilot not in assignees after request (is cloud agent enabled for $user, and does the App have Actions read/write?)"
      failed=1
      continue
    fi
    echo "assigned Copilot to #$n (base $base)"
  fi
  [ "${DRY_RUN,,}" = true ] || gh_api -o /dev/null -X DELETE \
    "https://api.github.com/repos/$REPO/issues/$n/labels/$QUEUE_LABEL" || true
done < <(jq -c '.[] | select(.pull_request == null)' <<<"$issues")

exit "$failed"
