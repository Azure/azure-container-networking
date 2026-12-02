#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
state=$(mktemp -d)
trap 'rm -rf "$state"' EXIT
export state

mock_az() {
    [[ $* == 'aks create --name test-cluster' ]] || return 99
    echo attempt >>"$state/attempts"
    if [[ $scenario == invalid ]]; then
        echo 'ERROR: (InvalidParameter) Invalid value' >&2
        return 2
    fi
    if [[ $scenario == recover && $(wc -l <"$state/attempts") -eq 2 ]]; then
        echo 'cluster created'
        return 0
    fi
    echo "ERROR: (Throttled) The PutManagedClusterHandler.PUT request limit has been exceeded, please retry again in $hint seconds." >&2
    return 3
}

sleep() {
    echo "$1" >>"$state/delays"
}

export -f mock_az sleep

check() {
    local scenario=$1 hint=$2 expected_status=$3 expected_attempts=$4
    local status=0
    : >"$state/attempts"
    : >"$state/delays"
    scenario=$scenario hint=$hint bash "$script_dir/aks-create-with-retry.sh" \
        mock_az aks create --name test-cluster >"$state/stdout" 2>"$state/stderr" || status=$?
    if [[ $status != "$expected_status" || $(wc -l <"$state/attempts") -ne "$expected_attempts" ]]; then
        cat "$state/stderr" >&2
        printf '%s: expected exit %d and %d attempts, got exit %d and %d attempts.\n' \
            "$scenario" "$expected_status" "$expected_attempts" "$status" "$(wc -l <"$state/attempts")" >&2
        return 1
    fi
    [[ $(wc -l <"$state/delays") -eq $((expected_attempts - 1)) ]]
}

check recover 40 0 2
grep -Fxq 'cluster created' "$state/stdout"
grep -Fq 'ERROR: (Throttled)' "$state/stderr"
read -r delay <"$state/delays"
(( delay >= 40 && delay <= 45 ))

check invalid 2 2 1
grep -Fq 'ERROR: (InvalidParameter)' "$state/stderr"

check exhausted 2 3 4
mapfile -t delays <"$state/delays"
for i in "${!delays[@]}"; do
    minimum=$((5 << i))
    (( delays[i] >= minimum && delays[i] <= minimum + 5 ))
done

check long_wait 121 3 1
grep -Fq 'exceeds the 120-second limit' "$state/stderr"
