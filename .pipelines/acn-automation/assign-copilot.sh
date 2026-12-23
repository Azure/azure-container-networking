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

issues=$(gh_api "https://api.github.com/repos/$REPO/issues?state=open&labels=$QUEUE_LABEL&per_page=100")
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
  if jq -e '.assignees | map(.login) | index("Copilot") or index("copilot-swe-agent[bot]")' <<<"$issue" >/dev/null; then
    echo "#$n already assigned to Copilot"
  else
    base=$(jq -r '.body // ""' <<<"$issue" | grep -oP '<!--\s*copilot-base:\s*\K[A-Za-z0-9._/-]+' | head -1 || true)
    base=${base:-master}
    if [ "${DRY_RUN,,}" = true ]; then
      echo "dry-run: would assign Copilot to #$n (base $base)"
      continue
    fi
    req=$(jq -nc --arg r "$REPO" --arg b "$base" \
      '{assignees:["copilot-swe-agent[bot]"],agent_assignment:{target_repo:$r,base_branch:$b}}')
    if ! resp=$(gh_api -X POST "https://api.github.com/repos/$REPO/issues/$n/assignees" -d "$req"); then
      echo "##vso[task.logissue type=error]#$n: assignment request failed"
      failed=1
      continue
    fi
    if ! jq -e '.assignees | map(.login | ascii_downcase) | any(startswith("copilot"))' <<<"$resp" >/dev/null; then
      echo "##vso[task.logissue type=error]#$n: Copilot not in assignees after request (is cloud agent enabled for $user?)"
      failed=1
      continue
    fi
    echo "assigned Copilot to #$n (base $base)"
  fi
  [ "${DRY_RUN,,}" = true ] || gh_api -o /dev/null -X DELETE \
    "https://api.github.com/repos/$REPO/issues/$n/labels/$QUEUE_LABEL" || true
done < <(jq -c '.[] | select(.pull_request == null)' <<<"$issues")

exit "$failed"
