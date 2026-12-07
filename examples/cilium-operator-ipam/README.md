# Azure Cilium IPAM installation

`azure-cilium-ipam` is a Linux CNI executable with an explicit `--register`
command. It consumes `spec.ipam.pool` and records reservations
in `status.ipam.used` on CiliumNode. Each conditional status update preserves
the operator's inventory, interface metadata and diagnostics.

Pod DEL removes only the matching reservation. The NIC secondary remains
available for another pod on the node. There is no excess-IP release,
cross-node transfer, multi-pool request/retention bookkeeping or annotation
ledger. No local allocation database or shared-state publisher is used.

Use clean or drained standalone Linux VMs, one primary NIC and secondary IPv4
addresses. Azure CNI keeps its existing endpoint store and normal cleanup
behavior. Do not install CNS, a Cilium agent or another primary CNI consumer
alongside this plugin.

## Build and configuration

Build with `make azure-cilium-ipam-binary`, or obtain the matching binary from
the Linux Azure CNI image/archive. Install `azure-vnet` and
`azure-cilium-ipam` from the same build into `/opt/cni/bin`.

Replace the node-specific values in `ipam-settings.json`. Supply a protected,
node-scoped kubeconfig at its configured path. The executable reloads that
input for each invocation; the platform owns credential renewal.

Derive the conflist from the golden Linux configuration:

```sh
bash cni/scripts/gen-transparent-tunnel-conflist.sh \
  cni/azure-linux.conflist /tmp/azure-transparent-tunnel.conflist
jq --arg master eth0 --slurpfile settings examples/cilium-operator-ipam/ipam-settings.json \
  '.plugins |= map(if .type == "azure-vnet" then
    .master = $master |
    .ipam = {"type":"azure-cilium-ipam","cilium":$settings[0]}
    else . end)' \
  /tmp/azure-transparent-tunnel.conflist > /tmp/10-azure.conflist
```

Inspect and install the generated file as the sole primary CNI configuration
at `/etc/cni/net.d/10-azure.conflist`. CNI and registration use the same
settings. `ipam.type` is the only mode selector. Unknown settings, including
`stateDir`, `releaseExcessIPs` and `coordinatePeers`, are rejected.

Set `master` to the selected host interface (`eth0` in the example). It is
required and is the sole interface setting for both Azure CNI and IPAM guest
discovery. The nested `ipam.cilium.interface` setting is not supported.
Install matching network and IPAM binaries together.

## Operator and permissions

Use the Azure-capable Cilium v1.20.1 image with the upstream 1.20.1 chart.
`operator-values.yaml` disables agent/CNI installation, excludes primary-address
allocation and disables excess release. It pins the upstream reference image;
override that image with the qualified MCR runtime digest as shown below.
`operator-generic` does not contain the Azure allocator. The operator installs
its matching CRDs; no separate chart or CRD publication is needed.

Run from this directory with Helm 3, curl and sha256sum available. Set
`OPERATOR_DIGEST` to the published, qualified digest (`sha256:...`) for
`mcr.microsoft.com/oss/v2/cilium/operator-azure:v1.20.1-1`, not the upstream
reference image's digest. Publication and qualification are prerequisites;
the repository contains no released MCR digest to substitute automatically.
Set the Azure subscription, resource group and target Kubernetes version.
The operator's managed identity needs permission to update the VM NICs.
The explicit node-management arguments preserve the profile's disabled
settings: this chart omits their false values from the ConfigMap, while the
operator defaults taint removal and node-condition updates to enabled.

```sh
set -eu
: "${OPERATOR_DIGEST:?Set the qualified MCR operator digest}"
: "${AZURE_SUBSCRIPTION_ID:?Set the Azure subscription ID}"
: "${AZURE_RESOURCE_GROUP:?Set the VM resource group}"
: "${KUBE_VERSION:?Set the target Kubernetes version}"
curl --fail --location --output cilium-1.20.1.tgz \
  https://helm.cilium.io/cilium-1.20.1.tgz
printf '%s  %s\n' \
  06210eef7c23d15f7699c79e2fe3a1ec9c389024c5c5c006ea04022d322449a2 \
  cilium-1.20.1.tgz | sha256sum --check
helm template cilium ./cilium-1.20.1.tgz --namespace kube-system \
  --kube-version "$KUBE_VERSION" --values operator-values.yaml \
  --set-string "operator.image.override=mcr.microsoft.com/oss/v2/cilium/operator-azure@${OPERATOR_DIGEST}" \
  --set-string "operator.extraArgs[0]=--remove-cilium-node-taints=false" \
  --set-string "operator.extraArgs[1]=--set-cilium-is-up-condition=false" \
  --set-string "azure.subscriptionID=${AZURE_SUBSCRIPTION_ID}" \
  --set-string "azure.resourceGroup=${AZURE_RESOURCE_GROUP}" > operator-rendered.yaml
```

Inspect the rendered resources before applying them. The only workload should
be the host-networked Azure operator using the selected MCR image; retain the
profile's allocation and node-management settings.

```sh
kubectl apply -f operator-rendered.yaml
kubectl rollout status --namespace kube-system deployment/cilium-operator --timeout=300s
```

Qualify the distributed image on all nodes, including the control-plane VM:
verify initial allocation, usage-driven pool growth and same-node/cross-node
NSG enforcement without weakening Azure CNI validation. Version 1.20.1 can
report standalone-VM incremental-refresh warnings that delay replenishment
until full resynchronization; this upgrade does not claim to fix them.
The plugin does not use the multi-pool release protocol.

Use `node-rbac.yaml` as a per-node template. Normal credentials can read their
Node and CiliumNode and patch only the CiliumNode **status subresource**.
They have no CiliumNode create/delete permission or spec/annotation patch
permission. Registration uses a separately authorized bootstrap identity.
No ARM allocation permission is needed by the plugin.

## Node registration

Keep the node out of workload scheduling until registration and qualified
supply are ready. Kubernetes must already contain the node, and operator/API
bootstrap must not depend on allocating an ordinary pod IP.

Deployment or node-provisioning tooling owns registration. It invokes the
binary's `--register` bootstrap command before enabling workload scheduling,
using a protected copy of the conflist with separate bootstrap credentials:

```sh
/opt/cni/bin/azure-cilium-ipam --config /secure/bootstrap.conflist --register
```

Registration creates the Node/VM binding and reserve settings only when the
CiliumNode does not exist. Replays validate existing ownership, the NIC
selector and reserve settings without overwriting usage. ADD does not
register or repair a missing object.
The Cilium Operator manages pool inventory after registration; ordinary CNI
credentials remain limited to reading the node and updating its usage.

Reservations carry a versioned owner containing the VM, boot, network, sandbox
and interface identities. After an actual reboot of the same bound VM,
ADD and DEL retire only recognized previous-boot reservations. No separate
service or command is required. On an idle node, old-boot usage remains until
the next ADD or DEL.

The host must use fresh sandbox identities after reboot and must not restore
stale pod endpoints, per-pod rules or endpoint files. Keep pod secondaries off
the host interface. Verify usable networking before scheduling.

## Failure behavior

ADD confirms a remote claim before returning an address. Duplicate ADD reuses
the same eligible reservation. An ineligible existing claim does not receive
a second IP. Exhaustion returns an error without changing the pool or recording
pending demand; the operator replenishes reserve from the published used map.

DEL can release by exact sandbox identity without endpoint state or current
NMAgent supply. It never frees a different owner at a reused address. API
failures return errors, and a later operation re-reads authoritative state to
resolve uncertain outcomes. No offline allocation or file-deletion fallback
exists.

The plugin rejects incompatible multi-pool state and an existing
`azure-container-networking.io/ipam-state` annotation rather than silently
discarding their ownership. Changing an active consumer requires drain and
resolved reservations; there is no automatic live format conversion.
