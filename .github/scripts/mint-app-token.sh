#!/usr/bin/env bash
# Mint a GitHub App installation token without ever reading the private key:
# the JWT is signed server-side by an Azure Key Vault (non-exportable) key.
# Requires: prior `azure/login` (OIDC) with "Key Vault Crypto User" on the key; az, openssl, jq, curl.
# Outputs: `token` to $GITHUB_OUTPUT (masked). Revoke at job end with:
#   curl -fsS -X DELETE -H "Authorization: Bearer $TOKEN" https://api.github.com/installation/token
set -euo pipefail
: "${KV_NAME:?}" "${KV_KEY_NAME:?}" "${APP_CLIENT_ID:?}" "${REPO:?owner/name}"
DEFAULT_PERMS='{"contents":"write","pull_requests":"write","issues":"write"}'
PERMISSIONS_JSON="${PERMISSIONS_JSON:-$DEFAULT_PERMS}"
EXPECTED_APP_SLUG="${EXPECTED_APP_SLUG:-acn-automation}"

b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }

now=$(date +%s)
header=$(printf '{"alg":"RS256","typ":"JWT"}' | b64url)
payload=$(printf '{"iat":%d,"exp":%d,"iss":"%s"}' $((now - 60)) $((now + 540)) "$APP_CLIENT_ID" | b64url)
digest=$(printf '%s.%s' "$header" "$payload" | openssl dgst -sha256 -binary | openssl base64 -A)

sig=$(az keyvault key sign --vault-name "$KV_NAME" --name "$KV_KEY_NAME" \
  --algorithm RS256 --digest "$digest" --query signature -o tsv | tr '+/' '-_' | tr -d '=')
jwt="$header.$payload.$sig"
[ -n "${GITHUB_ACTIONS:-}" ] && echo "::add-mask::$jwt"

gh_api() { curl -fsS -H "Authorization: Bearer $jwt" -H "Accept: application/vnd.github+json" \
  -H "X-GitHub-Api-Version: 2022-11-28" "$@"; }

slug=$(gh_api https://api.github.com/app | jq -r .slug)
if [ "$slug" != "$EXPECTED_APP_SLUG" ]; then echo "key signs for App '$slug', expected '$EXPECTED_APP_SLUG'" >&2; exit 1; fi

inst=$(gh_api "https://api.github.com/repos/$REPO/installation" | jq -r .id)
body=$(jq -nc --arg r "${REPO#*/}" --argjson p "$PERMISSIONS_JSON" '{repositories:[$r],permissions:$p}')
resp=$(gh_api -X POST "https://api.github.com/app/installations/$inst/access_tokens" -d "$body")
token=$(jq -r .token <<<"$resp")
if [ -z "$token" ] || [ "$token" = null ]; then echo "token mint failed" >&2; exit 1; fi
[ -n "${GITHUB_ACTIONS:-}" ] && echo "::add-mask::$token"

granted=$(jq -c '.permissions | del(.metadata)' <<<"$resp")
if [ "$(jq -S . <<<"$granted")" != "$(jq -S . <<<"$PERMISSIONS_JSON")" ]; then
  echo "granted permissions $granted differ from requested $PERMISSIONS_JSON" >&2
  curl -fsS -X DELETE -H "Authorization: Bearer $token" https://api.github.com/installation/token || true
  exit 1
fi
echo "App=$slug installation=$inst repos=$(jq -r '[.repositories[].full_name]|join(",")' <<<"$resp") permissions=$granted" >&2

if [ -n "${GITHUB_OUTPUT:-}" ]; then echo "token=$token" >> "$GITHUB_OUTPUT"; else echo "$token"; fi
