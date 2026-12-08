#!/usr/bin/env bash
set -euo pipefail

if [[ "${1:-}" != "aks" || "${2:-}" != "create" ]]; then
    exec az "$@"
fi

stderr=$(mktemp)
trap 'rm -f -- "$stderr"' EXIT

for attempt in 1 2 3; do
    if az "$@" 2>"$stderr"; then
        cat "$stderr" >&2
        exit 0
    else
        status=$?
    fi
    cat "$stderr" >&2
    if (( attempt == 3 )); then
        exit "$status"
    fi

    # Azure CLI renders the AKS PUT throttle message, not the Retry-After header.
    retry_after=$(sed -nE 's/.*The PutManagedClusterHandler\.PUT request limit has been exceeded for .*please retry again in ([0-9]+) seconds\..*/\1/p' "$stderr" | tail -n 1)
    if [[ -z "$retry_after" ]]; then
        exit "$status"
    fi

    printf 'AKS cluster creation throttled. Retrying in %s seconds (attempt %s of 3).\n' \
        "$retry_after" "$((attempt + 1))" >&2
    sleep "$retry_after"
done
