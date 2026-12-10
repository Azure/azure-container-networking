#!/usr/bin/env bash
set -euo pipefail

SUBSCRIPTION_ID=$1
RG=$2
PIPELINE_NAME=${3:-"swiftv2-long-running"}

LOCK_NAME="pipeline-do-not-delete"
DELETION_DUE_TIME=$(date -u -d "+14 days" "+%Y-%m-%dT%H:%M:%SZ")
TAGS="deletion_due_time=$DELETION_DUE_TIME gc_scenario=$PIPELINE_NAME gc_skip=true"

az account set --subscription "$SUBSCRIPTION_ID"

remove_managed_locks=false
for arg in "$@"; do
  if [[ "$arg" == "--remove-managed-locks" ]]; then
    remove_managed_locks=true
    break
  fi
done

if [[ "$remove_managed_locks" == true ]]; then
  # List existing clusters before creation, so a failed cluster cannot block cleanup.
  managed_groups=$(az aks list -g "$RG" \
    --query "[?name=='aks-1' || name=='aks-2'].nodeResourceGroup" -o tsv)
  for MC_RG in $managed_groups; do
    lock_id="/subscriptions/$SUBSCRIPTION_ID/resourceGroups/$MC_RG/providers/Microsoft.Authorization/locks/$LOCK_NAME"
    lock_ids=$(az lock list --resource-group "$MC_RG" \
      --query "[?name=='$LOCK_NAME'].id" -o tsv)
    while IFS= read -r existing_id; do
      if [[ "${existing_id,,}" == "${lock_id,,}" ]]; then
        echo "==> Removing lock $LOCK_NAME from managed resource group $MC_RG"
        az lock delete --name "$LOCK_NAME" --resource-group "$MC_RG"
      fi
    done <<< "$lock_ids"
  done
  exit 0
fi

# Tag and lock the main resource group
echo "==> Tagging resource group $RG"
az group update -n "$RG" --tags $TAGS 2>/dev/null || true

echo "==> Locking resource group $RG"
az lock create \
  --name "$LOCK_NAME" \
  --resource-group "$RG" \
  --lock-type CanNotDelete \
  --notes "Applied by long-running pipeline to prevent accidental deletion" \
  2>/dev/null || echo "  Lock already exists on $RG, skipping."

# Tag each AKS cluster's managed (MC_) resource group. Do not lock it: AKS must
# delete VMs, NICs and disks there during upgrades and node image reimages.
for CLUSTER in aks-1 aks-2; do
  MC_RG=$(az aks show \
    -g "$RG" -n "$CLUSTER" \
    --query nodeResourceGroup -o tsv 2>/dev/null || true)

  if [[ -z "$MC_RG" ]]; then
    echo "  [WARN] Could not find managed RG for $CLUSTER, skipping."
    continue
  fi

  echo "==> Tagging managed resource group $MC_RG"
  az group update -n "$MC_RG" --tags $TAGS 2>/dev/null || true
done

echo "All resource group locks and tags applied."
