#!/usr/bin/env bash
set -euo pipefail

if (( $# == 0 )); then
    echo "Usage: $0 az aks create [arguments]" >&2
    exit 2
fi

errors=$(mktemp)
trap 'rm -f "$errors"' EXIT

max_attempts=4
retry_hint='retry (again )?in ([0-9]+) seconds?'
for (( attempt = 1; attempt <= max_attempts; attempt++ )); do
    if "$@" 2>"$errors"; then
        cat "$errors" >&2
        exit 0
    else
        status=$?
    fi
    cat "$errors" >&2

    if (( attempt == max_attempts )) || ! grep -Eq '^ERROR: \(Throttled\)|^Code: Throttled[[:space:]]*$' "$errors"; then
        exit "$status"
    fi

    delay=$((5 << (attempt - 1)))
    if [[ $(<"$errors") =~ $retry_hint ]]; then
        wait_seconds=${BASH_REMATCH[2]}
        if (( ${#wait_seconds} > 3 || 10#$wait_seconds > 120 )); then
            echo "AKS retry wait exceeds the 120-second limit; not retrying." >&2
            exit "$status"
        fi
        if (( 10#$wait_seconds > delay )); then
            delay=$((10#$wait_seconds))
        fi
    fi
    delay=$((delay + RANDOM % 6))
    printf 'AKS create throttled (attempt %d/%d); retrying in %d seconds.\n' "$attempt" "$max_attempts" "$delay" >&2
    sleep "$delay"
done
