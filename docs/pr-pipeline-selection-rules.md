# PR pipeline selection rules (proposal)

Status: **draft for review; not implemented**. This document proposes how
[Azure Container Networking PR pipeline 95007](../.pipelines/pipeline.yaml)
should select cluster/E2E stages from changed files. It does not add a selector,
change YAML conditions, or alter which stages run today. The existing
[image test bundles](image-test-bundles.md) and their manual behavior are unchanged.

## Goals and non-goals

- Select **both** cluster creation and its E2E stage, or skip both. Skipping
  only E2E would still provision an unused cluster.
- Keep setup, Linux/Windows unit tests, coverage, governed/security checks, and
  a stable required PR check. Do not require each optional E2E stage in branch
  protection; a skipped stage must not look like a failed check.
- Automatically select suites for **direct PR builds**. Merge-queue, scheduled,
  tag, and explicit manual/full runs should get full coverage unless a named
  manual bundle is explicitly requested; this requires bypassing the existing
  path/tag filters where they currently prevent full coverage. The separate
  official/release pipeline and NPM pipeline are not being redesigned here.
- Keep cleanup independent of selection: it must still run after any attempted
  cluster creation, including failure or cancellation after partial provisioning.
  The existing global cleanup can safely tolerate nonexistent clusters.
- Fail open to full when the selector cannot establish a safe result. Do not
  silently skip tests because of an unreadable diff or an unknown source path.
- The current PR trigger [excludes `docs`](../.pipelines/pipeline.yaml). To
  provide a real mandatory check for docs-only PRs, remove that exclusion so
  setup and mandatory checks run without clusters. The GitHub
  [decoy workflow](../.github/workflows/acn-pr-decoy.yaml) currently succeeds
  unconditionally under `Azure Container Networking PR`; it is not proof that
  the Azure pipeline ran. Verify branch-protection check names explicitly.

## Current behavior and dependencies

The current [diff check](../hack/scripts/check-changed-files.sh) only emits
`RUN_WINDOWS_TESTS` and `RUN_CILIUM_TESTS`. Windows is skipped when all changed
files end in `_linux.go` or `_linux_test.go`. Cilium is skipped when every
change is under `cni/`, `ipam/`, or `network/`; otherwise it is enabled.
Linux Azure overlay, CNIv1 and dual-stack cluster stages are not generally
gated by that selector. Some E2E stages also have tag checks or implicit
conditions. The [bundle selector](../hack/scripts/image_test_bundle.py) already
inventories the 18 stage pairs; named bundles are explicit overrides and must
not silently change semantics (`cni-cns` currently selects all 18).

The current `full` bundle is **not guaranteed full coverage** for merge-queue
builds: the [diff template](../.pipelines/templates/git-diff-check.yaml)
recognizes merge-queue refs, and the legacy selector still skips Cilium when
all changes are under `cni/`, `ipam/`, or `network/`. Some `full` E2E stages
also retain tag checks. Guaranteed full coverage requires bypassing those
filters for merge queue, scheduled/tag, and explicit manual `full` runs.

The pipeline currently compiles binary/image/manifest stages out of direct
`refs/pull` builds for the default `full` bundle; named bundles and non-PR
builds include them. E2E depends on `publish`. The implementation must resolve
this dependency, not merely add path flags. Declared stages are not proof that
E2E ran.

### Which components actually run

| Area | Evidence and selection consequence |
| --- | --- |
| Standard Cilium E2E | The [scenario installer](../test/internal/kubernetes/utils_create.go) selects `azure-ipam` for `INSTALL_AZILIUM`, `INSTALL_CNS_NODESUBNET` and `INSTALL_OVERLAY`. The [network installer](../.pipelines/templates/network-install.yaml) then installs Cilium. Standard Cilium E2E does **not** deploy `azure-vnet` as its CNI. Ordinary `cni/` edits must not select Cilium clusters. |
| Azure CNI E2E | The same scenario installer selects `azure-vnet` or `azure-vnet-stateless` for Azure overlay, Swift, and Azure dual-stack. CNIv1 instead uses [its own installer](../.pipelines/templates/network-install-v1.yaml) and deploys `azure-vnet-ipam`. These paths select Azure CNI, not standard Cilium. |
| `azure-ipam/` vs root `ipam/` | `azure-ipam/` is a separate module that calls CNS and supplies the delegated plugin to standard Cilium. Root `ipam/` is a different package: [CNI IPAM](../cni/ipam/ipam.go) imports it, and the [CNIv1 Linux](../test/integration/manifests/cni/cni-installer-v1.yaml) and [Windows](../test/integration/manifests/cni/cni-installer-v1-windows.yaml) manifests deploy it. The root package also supplies the legacy address-pool error used by the Azure CNI network plugin. |
| `ipam/ciliumpool/` | Separate [Azure Cilium IPAM feature](cilium-operator-ipam.md): Azure CNI remains the network plugin, and CNS and the Cilium agent are not required. `cni/ipam/cilium/` is its entry point. It is not the `azure-ipam` plugin used by the standard Cilium suites; do not infer standard Cilium E2E coverage from this feature. |
| `network/` | The root network package is used by `cni/network` for Azure CNI endpoint/network management. CNS also uses `network/policy` and Linux `network/networkutils`; Cilium clusters install CNS. Keep shared CNS-used paths separate from Azure-only endpoint logic. |
| Static dependency, not a runtime CNI dependency | The [CNS conflist generator](../cns/cniconflist/generator_linux.go) imports `cni/network` for `OpModeTransparent`. This transitively compiles in root `network` and legacy `ipam`; it does not make Azure CNI the Cilium dataplane. Ordinary plugin edits can still be compile/unit-tested without creating Cilium clusters. Moving the constant to a lightweight shared package is a separate possible cleanup, not part of this draft. |

## Proposed path rules

For multiple changed paths, take the **union** of the suites below. An explicit
full or named bundle overrides automatic selection. Use suite-specific paths
when known rather than selecting all 18 for every change. For Go source, use
platform suffixes and explicitly known Windows-only paths; generic Go files
remain conservative for applicable Azure CNI Windows scenarios. No current
standard Cilium suite is Windows.

| Changed path | Proposed suite selection |
| --- | --- |
| `docs/`, README, or explicitly classified standalone tooling not consumed by these suites | No CNI/CNS/Cilium clusters; retain mandatory checks and applicable standalone tests. Remove the current `docs` trigger exclusion so the Azure pipeline can emit the mandatory check for docs-only PRs. |
| `npm/` | No CNI/CNS/Cilium clusters; retain Linux/Windows unit tests and existing NPM CI. The separate NPM pipeline is `195725`. |
| Ordinary `cni/` | Azure CNI suites only: `10-18` as applicable to the changed path/platform. Do not select `1-9` merely because `cni/` changed. Shared CNI API/client/config code used by CNS still gets unit/compile coverage; explicitly Cilium-specific feature code is handled separately below. |
| `cni/ipam/cilium/`, `cni/network/cilium*`, `ipam/ciliumpool/`, `examples/cilium-operator-ipam/`, `docs/cilium-operator-ipam.md` | Focused tests for the separate Azure Cilium IPAM feature; no standard Cilium suite unless it is explicitly wired to exercise that feature. |
| Root `ipam/` implementation (excluding `ipam/ciliumpool/`) | Legacy Azure CNIv1 `15-16` (Linux/Windows as applicable). Do not select standard Cilium solely for root `ipam/`. |
| `azure-ipam/` | Standard Cilium suites `1-9`; no Azure CNI E2E in this pipeline. The standalone image is not the legacy `azure-vnet-ipam` binary. |
| `cns/` | Azure CNIv2 `10-14,17-18` and standard Cilium `1-9` for broad CNS changes; CNIv1 `15-16` only when a known legacy dependency is affected. NodeSubnet-specific code selects `4`; Windows-specific code selects applicable Windows Azure CNI suites; distinguish CNS service, config, controllers and shared IPAM/API code when known. |
| Root `network/` and Azure CNI endpoint implementations | Azure CNI `10-18` as applicable; do not blanket-select Cilium. Keep `network/policy/` and `network/networkutils/` separately classified: CNS compiles/imports these, but route to Cilium only for a demonstrated relevant Linux/CNS behavior or while an unknown shared impact is being assessed. |
| `azure-iptables-monitor/` | Cilium eBPF `3,7,8`. |
| `azure-ip-masq-merger/` | Cilium eBPF overlay and dual-stack `7,8`. |
| `bpf-prog/ipv6-hp-bpf/` | Cilium standard/eBPF dual-stack `6,8`. |
| `cilium-log-collector/` | Cilium `1-9`: the common Cilium installer deploys it to each. |
| Cilium/Hubble/NodeSubnet configuration and scenario-specific tests | Shared Cilium config: `1-9` unless ownership narrows it; Hubble-only config/tests: `9`; `test/integration/cilium-nodesubnet/` and NodeSubnet-only setup: `4`. Do not assume all Cilium config also affects Azure CNI. |
| `test/integration/load/`, `test/validate/`, `test/internal/`, `hack/aks/`, shared `.pipelines/templates/` | Broad/full when shared. Suite-specific test/template paths select only their consumers. Shared install or cluster helpers can affect both families. |
| Shared Go dependencies, root `go.mod`/`go.sum`/workspace, `platform/`, `store/`, `common/`, or other unknown shared paths | Conservative broad selection; full when ownership is unclear. Refine via import reachability, but do not treat a compile-time edge as proof that a dataplane E2E is necessary. |
| Selector, pipeline configuration, unknown files, or failed/empty diff | Full fail-open; an empty diff is safe to skip only when the build is known to be a non-PR, not when PR refs could not be resolved. |

## Suite inventory

Numbers below are the IDs used in the matrix. Every row is one
**Create -> E2E** pair. Keep suite names and IDs aligned with the existing
[bundle inventory](image-test-bundles.md#selected-stage-pairs).

| ID | E2E stage | Dataplane / scenario |
| --- | --- | --- |
| 1 | `cilium_e2e` | Cilium Podsubnet (Swift) |
| 2 | `cilium_vnetscale_e2e` | Cilium Podsubnet VNET scale |
| 3 | `cilium_ebpf_podsubnet_e2e` | Cilium eBPF Podsubnet |
| 4 | `cilium_nodesubnet_e2e` | Cilium NodeSubnet |
| 5 | `cilium_overlay_e2e` | Cilium overlay |
| 6 | `cilium_dualstackoverlay_e2e` | Cilium dual-stack overlay |
| 7 | `cilium_ebpf_overlay_e2e` | Cilium eBPF overlay |
| 8 | `cilium_ebpf_ds_e2e` | Cilium eBPF dual-stack overlay |
| 9 | `cilium_h_overlay_e2e` | Cilium Hubble overlay |
| 10 | `linux_azure_overlay_e2e` | Azure CNI overlay Linux |
| 11 | `win_azure_overlay_e2e` | Azure CNI overlay Windows |
| 12 | `azure_overlay_stateless_e2e` | Azure CNI stateless overlay Windows |
| 13 | `aks_swift_e2e` | Azure CNI Swift Linux (stateless) |
| 14 | `aks_swift_vnetscale_e2e` | Azure CNI Swift VNET scale Linux |
| 15 | `aks_ubuntu_22_linux_e2e` | Legacy Azure CNIv1 Linux |
| 16 | `aks_windows_22_e2e` | Legacy Azure CNIv1 Windows |
| 17 | `linux_dualstackoverlay_e2e` | Azure CNI dual-stack overlay Linux |
| 18 | `win_dualstackoverlay_e2e` | Azure CNI dual-stack overlay Windows |

`swiftv2_manifold_e2e` is separately gated to the official nightly pipeline in
this entrypoint; it is not one of these 18 pairs and should not become a normal
PR suite as part of this proposal.

## Implementation and rollout (after review)

1. Use a checked-in path-to-suite matrix and a small selector in setup. Reuse
   the existing suite names and `run_<suite>` flags; add `auto` as the default
   while preserving explicit `full` and named values. The selector should log
   changed paths, selected suites, and a reason or fail-open fallback.
2. Diff the PR base/head merge base, not an arbitrary target HEAD. Handle
   renames and deletions against both paths, combined changes as a union, and
   unavailable Git refs as full. Detect merge queue, tag, schedule and manual
   build context; do not apply direct-PR optimization to those by accident.
   Bypass legacy diff/tag filters for guaranteed full runs.
3. Gate cluster and E2E stages independently from the same boolean; preserve
   prerequisite/failure propagation and failure diagnostics. Keep cleanup
   unconditional. Verify branch protection and maintain a stable aggregate
   result rather than making optional suites individually required.
4. Keep build/publish stages declared and gate them at runtime for direct PRs:
   build/publish selected components when E2E needs them. Preserve governed
   1ES/SBOM behavior and explicit image overrides. If a baseline image is used,
   it must not silently test an unrelated image for a changed component.
5. Start in shadow mode for 1-2 weeks: report proposed vs. current selection
   and cluster cost without changing execution. Add focused selector tests
   before enabling it, then canary direct PRs and check cleanup and branch
   protection before enabling it generally.

Review fixtures for the future implementation:

- Docs-only or NPM-only: no cluster/E2E stages.
- Docs-only direct PR: the Azure pipeline must trigger and emit a real stable
  check, without clusters. Merge-queue `cni/`-only change: full, including
  Cilium; do not reuse the current legacy skip rule.
- Ordinary `cni/` only: Azure CNI as applicable; never standard Cilium solely
  because `cni/` changed.
- Root `ipam/` only: legacy CNIv1 `15-16`; `azure-ipam/` only: Cilium `1-9`.
- `cns/` plus `cni/`: union of their suites, not Cilium merely because of `cni/`.
- `azure-iptables-monitor/`: `3,7,8`; `azure-ip-masq-merger/`: `7,8`;
  `bpf-prog/ipv6-hp-bpf/`: `6,8`.
- Linux-only vs. generic Go, Windows-only files, Hubble-only, NodeSubnet-only,
  rename/delete, multi-area union, unknown path, empty/unavailable diff,
  explicit `full`/named bundle, merge queue and scheduled/tag builds.

## Review requested

- CNI/CNS owners: confirm suite ownership, especially the `network/` split and
  whether any CNIv1 path genuinely depends on CNS.
- Infra owners: confirm direct-PR build/publish handling, stable required check,
  and cleanup behavior before runtime implementation.
- NPM owners: confirm standalone NPM changes should not select these clusters.
