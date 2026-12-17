# CNS BoltDB State Store Plan

Container Networking Service (CNS) currently writes state to two separate JSON files: `azure-cns.json` and `azure-endpoints.json`. Independent file writes cannot update network containers (NCs), IP assignments, endpoint records, and delete markers in one atomic step. A crash or race between the two files can leave memory and disk out of sync.

The unified BoltDB state store replaces split JSON writes with one `bbolt` database file named `azure-cns.db`. Every pod IP allocation, release, endpoint update, and NC update commits or aborts inside one transaction. Note: this document follows ASD-STE100 structural rules, and no automated tool certifies full dictionary compliance.

```mermaid
flowchart TD
    JSON[JSON Authority: azure-cns.json + azure-endpoints.json] -->|Dark binary runs read-only check| Shadow[Shadow Import Metric]
    Shadow -->|EnableBoltStateStore=true, StateStoreBackend=bolt| Import[Atomic ImportLegacy]
    Import -->|Sets LegacyImportComplete and Authority=bolt| Bolt[Bolt Authority: azure-cns.db]
    Bolt -->|Normal startup if Authority=json requested| Fence[Fail Closed: Stale JSON Blocked]
    Bolt -->|StateStoreBackend=json, StateStoreMode=rollback-to-json| Export[Atomic ExportLegacy with fsync]
    Export -->|Sets RollbackExportComplete and Authority=json| Cooling[JSON Cooling: StateStoreMode=normal]
    Cooling -->|Re-upgrade with StateStoreBackend=bolt| Reimport[Same-Boot Safe ReimportLegacy]
    Reimport --> Bolt
```

## Current Repository Status

No open GitHub issue tracks the BoltDB state feature in `Azure/azure-container-networking`. Only `#4829` tracks the out-of-order CNI race on legacy JSON files. Two prerequisite stacks already merged to `master`, while the BoltDB implementation remains unshipped across 20 branches.

1. Prerequisite PRs `#4696`, `#4697`, `#4698`, and `#4502` merged JSON cache rollback, serialized IPAM locks, and delete tombstones. A tombstone is a marker that blocks late pod creates after a delete.
2. Prerequisite PRs `#4760`, `#4761`, and `#4762` merged monotonic NC versions, unique IP validation, and atomic multi-NC goal updates.
3. Prerequisite PRs `#4905` through `#4908`, `#5157`, and `#5215` merged the CNS IPAM Unix socket and pod environment overrides.
4. Branch `origin/users/rbtr/bolt-handoff-e2e-v3` (`589aa9361`) holds 105 unshipped commits from 26 pull requests (`#4552` through `#4814`) closed for inactivity.
5. Fork branch `rbtr/azure-container-networking:feat/bolt-store` (`c4a02aa287`) holds the earlier July 2026 prototype with `saveState` and `BootPolicy` wiring.

## Architectural Simplifications

The August 2026 branch split tried to solve storage migration and CNI ownership transfer in the same step. That coupling added 1,800 lines of live CNI import code and an 18-transition handoff matrix with unfenced restart hazards. Three simplifications cut scope, remove failure modes, and speed up delivery:

1. Decouple CNI ownership transfer from BoltDB migration. Stateless CNI is a mode where CNS stores endpoints instead of CNI. Stateful CNI pools must switch to stateless CNI on JSON first through existing `PopulateCNSEndpointState` logic on `master`. Once CNS owns endpoint state on JSON, `ImportLegacy` moves that node to BoltDB. Delete `cns/state/cni_import.go`, `cns/cni_ownership_contract.go`, and `.pipelines/cni/state-migration/handoff.jobs.yaml`.
2. Restrict initial BoltDB support to `ChannelMode` set to `CRD` with `ManageEndpointState` set to `true` and `InitializeFromCNI` set to `false`. Reject `Direct`, `Managed`, `MultiTenantCRD`, and `AzureHost` at startup until each mode has dedicated tests and E2E lanes.
3. Run a read-only shadow import on `json` startup when `azure-cns.db` does not exist. Dark means compiled into the binary, but off by default. While BoltDB ships dark, `DryRunImportLegacy` parses the live JSON files on every node and records `cns_persistent_state_shadow_import_total`. That metric proves legacy file compatibility across production before any node activates BoltDB.

## Defects Repaired Before Release

Code review and dual independent audits identified storage, concurrency, compatibility, and pipeline defects on `bolt-handoff-e2e-v3`. Every staged PR incorporates the repairs below.

### Storage, Migration, and Authority Fencing

Legacy JSON files on real AKS nodes differ from synthetic test fixtures, and partial rollbacks can corrupt JSON files. The `cns/state` engine repairs seven defects:

1. Accept `null` maps (`ContainerIDByOrchestratorContext`, `ContainerStatus`, `Networks`, `PnpIDByMacAddress`) and zero `TimeStamp` values in `azure-cns.json` during `ImportLegacy`. `KubernetesCRD` leaves `ContainerIDByOrchestratorContext` nil on `master`.
2. Remove `DisallowUnknownFields` when decoding external legacy JSON files, and carry `DncPartitionKey` (added in `#5170`) across `Metadata`, `ImportLegacy`, and `ExportLegacy`.
3. Export and import delete markers under `"EndpointDeleteIntents"` to match `cns/restserver/const.go`, while accepting `"DeleteIntents"` as an import fallback. Replay active markers before reconstructing IP ownership on import.
4. Normalize empty interface keys (`""`) to `"eth0"` (`InfraNIC`) on import, allow nameless PATCH-created endpoints without assignments, and accept non-UUID secondary IP keys.
5. Initialize new unimported databases with `AuthorityJSON` instead of `AuthorityBolt`, and remove the pre-lock `os.Remove` race in `OpenContext`. Only `ImportLegacy` sets `AuthorityBolt` and `LegacyImportComplete`.
6. Require `LegacyImportComplete` and `AuthorityBolt` before `ExportLegacy` writes rollback files. If a node never completed BoltDB import, rollback leaves existing JSON files untouched.
7. Preserve live endpoints and active delete markers during `ReimportLegacy` on the same OS boot. Apply `BootPolicy` only when the OS boot identifier changed.

### Runtime Concurrency and CNI Compatibility

Production CNI, `azure-ipam`, `fsnotify`, and controller callers send payloads and hold locks that break the August 2026 adapter. The `cns/restserver` and `cns/service` layer repairs eight defects:

1. Remove `adapter.mu` and use `service.Lock()` as the single outer lock around `state.DB` transactions and cache projections. Calling `applyProjection` from `saveState()` otherwise causes a self-deadlock on `service.Lock()`.
2. Wire `saveState()`, `saveNetworkContainerGoalStates()`, `SetNodeOrchestrator()`, `SyncHostNCVersion()`, `UpdateNetworkContainerIPv6Configuration()`, `MustEnsureNoStaleNCs()`, and locked `SavePnpIDMacaddressMapping()` to persist durable state in BoltDB.
3. Preserve in-memory `PendingRelease` IP states across BoltDB cache projections so IPAM pool scale-down never hands reclaiming IPs to new pods.
4. Allow `PodKey` to equal `InfraContainerID` when `InterfaceID` holds `container[:8]-eth0` under `InfraIDPodInfoScheme`. Match idempotent (safe to run more than once) ADD replays by `PodKey` when imported `InterfaceID` is empty.
5. Delete `Endpoints[containerID]` inside `ReleaseEndpoint` alongside `Assignments` and `IPOwners`, because Cilium, `fsnotify`, and stateless CNI do not call `DELETE /network/endpoints/{id}` for infra NICs. Add a tombstoneless `RollbackEndpoint` for SwiftV2 ADD failure cleanup.
6. Serve `GET /network/endpoints/{id}` from projected `service.EndpointState` with 8-character prefix lookup instead of returning `ErrStoreEmpty`.
7. Default empty `Ifname` on ADD to `"eth0"`, migrate `""` to `"eth0"` on PATCH, accept empty pod names from `fsnotify` missed deletes, accept single-IP subset deletes from dual-stack CNI, and skip non-infra NICs during IPAM inventory checks.
8. Fence `json/normal` startup when `azure-cns.db` already has `AuthorityBolt`, set `BootPolicy` (`ClearEndpoints: true` on Linux, `ClearEndpoints: false` on Windows, `HostVersion: "-1"` on readiness reset), call `logger.SetContextDetails` after state restore, and gate HTTP, TLS, and Unix socket listeners until startup succeeds.

## Staged Pull Request Stack

After this plan PR, the implementation lands in four sequential, reviewable pull requests on `master`. Every PR keeps BoltDB dark by default (`EnableBoltStateStore: false`, `StateStoreBackend: "json"`, `StateStoreMode: "normal"`).

1. PR 1 (Foundations and Readiness): Add `platform.BootID()`, package-based `cns/Dockerfile` builds, `.gitignore` `/service` fix, fail-closed `ValidateStateStore`, pod environment overrides (`CNS_ENABLE_BOLT_STATE_STORE`, `CNS_STATE_STORE_BACKEND`, `CNS_STATE_STORE_MODE`, `CNS_PERSISTENT_STATE_DEBUG_ENABLED`), `/readyz` conflist gating and DaemonSet `readinessProbe`, `summarydiff`, and `test/validate/persistent_state.go`.
2. PR 2 (Unified State Engine): Add `go.etcd.io/bbolt` `v1.4.3`, `cns/state` transactions, snapshot invariants, forward-compatible `ImportLegacy`, `DryRunImportLegacy`, authority-fenced `ExportLegacy`, `ReimportLegacy`, bounded Prometheus metrics, fuzz tests, and the 90 percent coverage gate (`make test-state-coverage`).
3. PR 3 (Transactional Runtime and Dark Startup): Wire `cns/restserver` and `cns/service` single-lock durable persistence, transactional ADD, DEL, rollback, GET, PATCH, DELETE handlers, `PendingRelease` preservation, stale-JSON startup fencing, `CRD` mode allowlist, listener gating, and JSON-startup shadow import metrics.
4. PR 4 (E2E Release Gate): Add `.pipelines/cni/state-migration/` lifecycle lanes for Linux Cilium Overlay and Windows/Linux Stateless CNI Overlay, plus repaired `-tags=load` fault-injection tests in `test/integration/state/`.

## Online Production Rollout

Do not edit shared ConfigMaps in place during live rollouts because unrolled pods can read the new configuration early. Control activation per DaemonSet revision with pod environment overrides and `/readyz` gating.

1. Deploy the dark CNS binary from PR 3 across production pools with `EnableBoltStateStore=false`.
2. Make sure that `cns_persistent_state_shadow_import_total{result="error"}` stays at zero across target `CRD` pools during soak.
3. On stateful CNI pools that will adopt BoltDB, transition to stateless CNI on JSON first and make sure that `ManageEndpointState=true` and `InitializeFromCNI=false` are stable.
4. On a canary CNS-managed `CRD` node pool, set DaemonSet pod environment variables `CNS_ENABLE_BOLT_STATE_STORE=true`, `CNS_STATE_STORE_BACKEND=bolt`, and `CNS_STATE_STORE_MODE=normal` with `maxUnavailable: 1`.
5. Make sure that `/readyz` turns green, `cns_persistent_state_info{authority="bolt"}` equals `1`, `cns_persistent_state_invariant_failures_total` equals `0`, and pod churn reuses released IPs cleanly.
6. Expand the pod environment overrides across production `CRD` CNS-managed pools in rings.

## Online Rollback Procedure

Do not disable `EnableBoltStateStore` or revert to `StateStoreMode=normal` before rollback export finishes. CNS will refuse to start on stale JSON while `azure-cns.db` holds `Authority=bolt`, and pre-Bolt binaries would read frozen JSON files.

1. Keep the Bolt-capable CNS binary deployed and set `CNS_ENABLE_BOLT_STATE_STORE=true`, `CNS_STATE_STORE_BACKEND=json`, and `CNS_STATE_STORE_MODE=rollback-to-json` on the DaemonSet.
2. Wait for the DaemonSet rollout to finish on every node in the pool. CNS exports `azure-cns.db` to fsynced JSON files, sets `Authority=json`, and serves on JSON.
3. Make sure that `cns_persistent_state_info{authority="json"}` equals `1` on every node in the pool.
4. Set `CNS_STATE_STORE_MODE=normal` while keeping `CNS_STATE_STORE_BACKEND=json` and `CNS_ENABLE_BOLT_STATE_STORE=true` for one cooling rollout.
5. After all nodes run in cooling mode with `Authority=json`, remove the pod environment overrides or set `CNS_ENABLE_BOLT_STATE_STORE=false`.

## Documentation and DRI Troubleshooting Backlog

Before enabling BoltDB on production canary node pools, ACN documentation and DRI troubleshooting guides (TSGs) must cover transition and steady-state operations. Track and deliver these four guides in the backlog:

1. Component reference (`cns/doc/bolt-state-store.md`): Document Linux and Windows database and lock file paths, `bbolt` bucket schemas, `BootPolicy` behavior across OS reboots, and pod environment override precedence.
2. Observability reference (`docs/persistent-state-observability.md`): Document `cns_persistent_state_shadow_import_total` dark soak thresholds, `cns_persistent_state_*` metrics, `/readyz` readiness checks, and `/debug/persistent-state/status` and `/snapshot` payloads.
3. Transition DRI TSG (`docs/tsg/cns-bolt-state-dri.md`): Provide on-call playbooks for shadow import errors during dark soak, `ImportLegacy` startup failures, `refusing JSON startup while Bolt database remains authoritative` fence recovery, and emergency `rollback-to-json` execution.
4. Steady-state Bolt DRI TSG (`docs/tsg/cns-bolt-state-dri.md`): Provide on-call playbooks for `0/1 Ready` `/readyz` failures, `ErrDeleteIntent` 10-minute tombstone blocks, `PendingProgramming` vs `PendingRelease` IP state checks, and single-node `ErrCorrupt` drain and reimage recovery.

