#!/usr/bin/env bash
# Assigns Copilot cloud agent to issues queued by automation.
#
# GitHub only lets user tokens assign Copilot (installation tokens such as acn-automation's are
# rejected), so this uses a user token stored as Key Vault secret $KV_SECRET_NAME: a PAT, or later
# a GitHub App user-to-server token. It is readable only by this pipeline's master run, which the
# service connection's branch check enforces.
#
# Queue contract: an open issue labeled $QUEUE_LABEL whose author is in $ALLOWED_AUTHORS. Copilot
# branches from the base named in an optional body marker `<!-- copilot-base: release/vX.Y -->`
# (default master). On success the label is removed, so each issue is assigned once.
set -euo pipefail

: "${REPO:?owner/name}" "${KV_NAME:?}" "${DRY_RUN:=false}"
: "${KV_SECRET_NAME:=copilot-assign-token}" "${QUEUE_LABEL:=copilot-assign}"
: "${ALLOWED_AUTHORS:=github-actions[bot] acn-automation[bot]}"

# The identity holds "Key Vault Secrets User" on this one secret only, so it cannot list the vault.
kv_err=$(mktemp)
if ! token=$(az keyvault secret show --vault-name "$KV_NAME" --name "$KV_SECRET_NAME" --query value -o tsv 2>"$kv_err"); then
  echo "##vso[task.logissue type=warning]Cannot read Key Vault secret '$KV_SECRET_NAME' (not created or no access); skipping Copilot assignment: $(head -c 300 "$kv_err")"
  exit 0
fi
[ -n "$token" ] || { echo "secret $KV_SECRET_NAME is empty" >&2; exit 1; }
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
