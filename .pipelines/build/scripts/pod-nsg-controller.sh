#!/bin/bash
set -euo pipefail

: "${REPO_ROOT:?}" "${OUT_DIR:?}" "${OS:?}" "${ARCH:?}" "${POD_NSG_CONTROLLER_VERSION:?}"
if [[ "$OS" != linux || ! "$ARCH" =~ ^(amd64|arm64)$ ]]; then
    echo "Pod NSG Controller supports only linux/amd64 and linux/arm64" >&2
    exit 1
fi

mkdir -p "$OUT_DIR/bin"
cd "$REPO_ROOT/pod-nsg-controller"
CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" GOEXPERIMENT=ms_nocgo_opensslcrypto \
    go build -trimpath -ldflags "-s -w -X main.version=$POD_NSG_CONTROLLER_VERSION" \
    -o "$OUT_DIR/bin/pod-nsg-controller" ./cmd
