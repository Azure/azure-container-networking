#!/usr/bin/env bash
# Prints a fresh acn-automation user-to-server token (acting as the user who authorized the App).
#
# Copilot assignment rejects App installation tokens but accepts App user tokens. Those expire
# after 8 hours and come with a refresh token valid for 6 months that rotates on every use, so
# each run exchanges the stored refresh token and writes the new one back to Key Vault. The
# twice-daily runs keep it alive indefinitely; no PAT is involved. Bootstrap once with
# authorize-app-user.sh. Device-flow tokens refresh without a client secret.
#
# Refreshing invalidates the previous access and refresh tokens, so runs must not overlap: the
# service connection's Exclusive Lock check plus `lockBehavior: sequential` in pr-opener.yaml
# serialize them. The single retry only covers transient failures.
set -euo pipefail
: "${KV_NAME:?}" "${APP_CLIENT_ID:?}"
: "${KV_REFRESH_SECRET:=acn-automation-user-refresh-token}"

kv_get() { az keyvault secret show --vault-name "$KV_NAME" --name "$1" --query value -o tsv; }

for attempt in 1 2; do
  refresh=$(kv_get "$KV_REFRESH_SECRET")
  [ -n "$refresh" ] || { echo "Key Vault secret $KV_REFRESH_SECRET is empty" >&2; exit 1; }
  echo "##vso[task.setsecret]$refresh" >&2
  resp=$(curl -fsS -X POST -H "Accept: application/json" https://github.com/login/oauth/access_token \
    --data-urlencode "client_id=$APP_CLIENT_ID" \
    --data-urlencode grant_type=refresh_token --data-urlencode "refresh_token=$refresh") || resp='{}'
  access=$(jq -r '.access_token // empty' <<<"$resp")
  new_refresh=$(jq -r '.refresh_token // empty' <<<"$resp")
  if [ -n "$access" ] && [ -n "$new_refresh" ]; then break; fi
  err=$(jq -r '.error // "unknown"' <<<"$resp")
  echo "refresh attempt $attempt failed: $err" >&2
  if [ "$attempt" = 2 ]; then
    echo "re-run authorize-app-user.sh if the refresh token expired or was revoked" >&2
    exit 1
  fi
  sleep "${RETRY_SLEEP:-10}"
done
echo "##vso[task.setsecret]$access" >&2
echo "##vso[task.setsecret]$new_refresh" >&2

# The old refresh token is now invalid, so persisting the new one is critical; retry, and keep
# the value off the command line.
umask 077
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
printf '%s' "$new_refresh" >"$tmp"
saved=false
for _ in 1 2 3; do
  if az keyvault secret set --vault-name "$KV_NAME" --name "$KV_REFRESH_SECRET" --file "$tmp" \
    --expires "$(date -u -d '+180 days' +%Y-%m-%dT%H:%M:%SZ)" -o none; then
    saved=true
    break
  fi
  sleep 5
done
if [ "$saved" != true ]; then
  echo "failed to store the rotated refresh token; authorize-app-user.sh must be re-run" >&2
  exit 1
fi

printf '%s\n' "$access"
