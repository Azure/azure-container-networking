#!/bin/bash
set -euo pipefail

: "${REPO_ROOT:?}" "${OUT_DIR:?}" "${BUILD_POD_NSG_CONTROLLER:?}"

CNI_VERSION=$(make -s -C "$REPO_ROOT" cni-version)
if [[ ! "$CNI_VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([.-][a-zA-Z0-9.-]+)?$ ]]; then
    echo "Expected a versioned ACN source ref, got: $CNI_VERSION" >&2
    exit 1
fi
ACN_COMMIT=$(git -C "$REPO_ROOT" rev-parse HEAD)
CONTROLLER_COMMIT=
CONTROLLER_VERSION=

if [[ "${BUILD_POD_NSG_CONTROLLER,,}" == true ]]; then
    : "${CONTROLLER_ROOT:?}"
    CONTROLLER_COMMIT=$(git -C "$CONTROLLER_ROOT" rev-parse HEAD)
    CONTROLLER_VERSION=$(git -C "$CONTROLLER_ROOT" describe --tags --always)
    if [[ ! "$CONTROLLER_VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([.-][a-zA-Z0-9.-]+)?$ ]]; then
        echo "Expected a versioned controller source ref, got: $CONTROLLER_VERSION" >&2
        exit 1
    fi
    MSFT_GO_IMAGE=$(awk '/^FROM.*mcr.microsoft.com\/oss\/go\/microsoft\/golang/ {
        for (i = 1; i <= NF; i++) if ($i ~ /^mcr\./) { print $i; exit }
    }' "$REPO_ROOT/cni/Dockerfile")
    RUNTIME_IMAGE=$(awk '/^FROM.*azurelinux\/distroless\/base.* AS linux/ {
        for (i = 1; i <= NF; i++) if ($i ~ /^mcr\./) { print $i; exit }
    }' "$REPO_ROOT/.pipelines/build/dockerfiles/cni.Dockerfile")
    if [[ "$MSFT_GO_IMAGE" != *@sha256:* || "$RUNTIME_IMAGE" != *@sha256:* ]]; then
        echo "CNI must pin its Microsoft Go and Linux runtime images by digest" >&2
        exit 1
    fi
    mkdir -p "$OUT_DIR/pod-nsg-controller"
    git -C "$CONTROLLER_ROOT" archive HEAD | tar -x -C "$OUT_DIR/pod-nsg-controller"
    sed "s|__ACN_CNI_RUNTIME_IMAGE__|$RUNTIME_IMAGE|" \
        "$REPO_ROOT/.pipelines/build/dockerfiles/pod-nsg-controller.Dockerfile.in" \
        > "$OUT_DIR/.pipelines/build/dockerfiles/pod-nsg-controller.Dockerfile"
    echo "##vso[task.setvariable variable=podNsgControllerVersion;isOutput=true]$CONTROLLER_VERSION"
    echo "##vso[task.setvariable variable=podNsgControllerGoImage;isOutput=true]$MSFT_GO_IMAGE"
fi

# Git hashes and the validated version strings contain no JSON metacharacters.
{
    printf '{\n  "azure-container-networking": {"commit": "%s", "version": "%s"}' \
        "$ACN_COMMIT" "$CNI_VERSION"
    if [[ -n "$CONTROLLER_COMMIT" ]]; then
        printf ',\n  "pod-nsg-controller": {"commit": "%s", "version": "%s"}' \
            "$CONTROLLER_COMMIT" "$CONTROLLER_VERSION"
    fi
    printf '\n}\n'
} > "$OUT_DIR/release-sources.json"
