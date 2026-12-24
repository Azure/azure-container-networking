#!/usr/bin/env bash
# One-time (and after revocation or 6 months without a pipeline run): authorize the
# acn-automation App to act as you, and store its refresh token in Key Vault for app-user-token.sh.
# Run locally after `az login`; you need permission to set the secret. Uses the OAuth device flow,
# so no client secret or redirect URL is needed; the App must have "Enable Device Flow" checked.
set -euo pipefail
: "${KV_NAME:=GH-AzureNetworking-KV}" "${APP_CLIENT_ID:=Iv23liNkk2XaNRlwqOXN}"
: "${KV_REFRESH_SECRET:=acn-automation-user-refresh-token}"

code=$(curl -fsS -X POST -H "Accept: application/json" https://github.com/login/device/code \
  --data-urlencode "client_id=$APP_CLIENT_ID")
device_code=$(jq -r .device_code <<<"$code")
interval=$(jq -r '.interval // 5' <<<"$code")
echo "Open $(jq -r .verification_uri <<<"$code") and enter code: $(jq -r .user_code <<<"$code")"

while :; do
  sleep "$interval"
  resp=$(curl -fsS -X POST -H "Accept: application/json" https://github.com/login/oauth/access_token \
    --data-urlencode "client_id=$APP_CLIENT_ID" --data-urlencode "device_code=$device_code" \
    --data-urlencode grant_type=urn:ietf:params:oauth:grant-type:device_code)
  case $(jq -r '.error // "ok"' <<<"$resp") in
    ok) break ;;
    authorization_pending) ;;
    slow_down) interval=$((interval + 5)) ;;
    *) echo "authorization failed: $(jq -r '.error_description // .error' <<<"$resp")" >&2; exit 1 ;;
  esac
done

refresh=$(jq -r '.refresh_token // empty' <<<"$resp")
if [ -z "$refresh" ]; then
  echo "no refresh token returned: enable 'Expire user authorization tokens' in the App settings" >&2
  exit 1
fi
# Prove the pipeline's secretless refresh (app-user-token.sh) works before storing anything.
resp=$(curl -fsS -X POST -H "Accept: application/json" https://github.com/login/oauth/access_token \
  --data-urlencode "client_id=$APP_CLIENT_ID" --data-urlencode grant_type=refresh_token \
  --data-urlencode "refresh_token=$refresh")
refresh=$(jq -r '.refresh_token // empty' <<<"$resp")
if [ -z "$refresh" ]; then
  echo "refresh without client secret failed: $(jq -r '.error_description // .error' <<<"$resp")" >&2
  exit 1
fi
access=$(jq -r .access_token <<<"$resp")
login=$(curl -fsS -H "Authorization: Bearer $access" https://api.github.com/user | jq -r .login)

umask 077
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
printf '%s' "$refresh" >"$tmp"
az keyvault secret set --vault-name "$KV_NAME" --name "$KV_REFRESH_SECRET" --file "$tmp" \
  --expires "$(date -u -d '+180 days' +%Y-%m-%dT%H:%M:%SZ)" -o none
echo "stored refresh token for $login in $KV_NAME/$KV_REFRESH_SECRET"
