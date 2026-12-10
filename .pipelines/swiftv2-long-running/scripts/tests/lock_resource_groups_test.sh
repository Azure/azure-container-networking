#!/usr/bin/env bash
set -euo pipefail

script="$(dirname "$0")/../lock_resource_groups.sh"

az() {
  case "$1 $2" in
    "account set") ;;
    "aks list")
      [[ "$CASE" != "cluster_error" ]] || return 1
      if [[ "$CASE" != "empty" ]]; then
        printf '%s\n' MC_one MC_two
      fi
      ;;
    "lock list")
      [[ "$CASE" != "list_error" ]] || return 1
      if [[ "$4" == "MC_one" ]]; then
        echo "/subscriptions/sub/resourceGroups/MC_one/providers/Microsoft.Authorization/locks/pipeline-do-not-delete"
      else
        echo "/subscriptions/sub/resourceGroups/MC_two/providers/Microsoft.Compute/virtualMachines/vm/providers/Microsoft.Authorization/locks/pipeline-do-not-delete"
      fi
      ;;
    "lock delete")
      [[ "$CASE" != "delete_error" ]] || return 1
      echo "DELETED $6"
      ;;
    *) echo "Unexpected az call: $*" >&2; return 1 ;;
  esac
}
export -f az

export CASE=normal
output=$(bash "$script" sub rg pipeline --remove-managed-locks)
[[ "$output" == *"DELETED MC_one"* && "$output" != *"DELETED MC_two"* ]]

output=$(bash "$script" sub rg "long running pipeline" --remove-managed-locks)
[[ "$output" == *"DELETED MC_one"* && "$output" != *"DELETED MC_two"* ]]

export CASE=empty
output=$(bash "$script" sub rg pipeline --remove-managed-locks)
[[ "$output" != *"DELETED"* ]]

for CASE in cluster_error list_error delete_error; do
  export CASE
  if bash "$script" sub rg pipeline --remove-managed-locks >/dev/null 2>&1; then
    echo "Expected failure for $CASE" >&2
    exit 1
  fi
done

echo "Managed lock preflight tests passed"
